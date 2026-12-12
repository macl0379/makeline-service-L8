package main

import (
    "bytes"
    "context"
    "encoding/json"
    "errors"
    "fmt"
    "log"
    "net/http"
    "strings"
    "time"

    "go.mongodb.org/mongo-driver/v2/bson"
    "go.mongodb.org/mongo-driver/v2/mongo"
)

var errStock = errors.New("inventory unavailable")
var inventoryHTTP = &http.Client{Timeout: 8 * time.Second}

// The product service is the only component that modifies stock.
// Replaying the same order ID is safe even after crashes or lost HTTP responses.
func inventoryRequest(ctx context.Context, o Order, i Item, action string) error {
    base := strings.TrimRight(env("PRODUCT_SERVICE_URL", "http://product-service:3002"), "/")
    path := fmt.Sprintf("%s/internal/inventory/%d/%s", base, i.ProductID, action)
    body, err := json.Marshal(map[string]any{"order_id": o.ID, "quantity": i.Quantity})
    if err != nil { return err }
    req, err := http.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(body))
    if err != nil { return err }
    req.Header.Set("Content-Type", "application/json")
    res, err := inventoryHTTP.Do(req)
    if err != nil { return err }
    defer res.Body.Close()
    if res.StatusCode == http.StatusNoContent { return nil }
    if action == "reserve" && (res.StatusCode == http.StatusConflict || res.StatusCode == http.StatusNotFound) {
        return errStock
    }
    return fmt.Errorf("inventory %s returned HTTP %d", action, res.StatusCode)
}

func reserveOrder(ctx context.Context, db *mongo.Collection, o Order) error {
    for _, i := range o.Items {
        err := inventoryRequest(ctx, o, i, "reserve")
        if errors.Is(err, errStock) {
            // Partial reservations may exist. Mark cancellation and schedule release
            // durably before making any compensation requests.
            _, err = db.UpdateOne(ctx, bson.M{"_id": o.ID, "status":"reserving", "inventoryState":"reserving"},
                bson.M{"$set":bson.M{"status":"cancelled", "cancelledAt":time.Now().UTC(),
                    "inventoryState":"release_pending"}})
            return err
        }
        if err != nil { return err } // Retry without double-deducting completed lines.
    }
    _, err := db.UpdateOne(ctx, bson.M{"_id":o.ID, "status":"reserving", "inventoryState":"reserving"},
        bson.M{"$set":bson.M{"status":"pending", "inventoryState":"reserved"}})
    return err
}

func releaseOrder(ctx context.Context, db *mongo.Collection, o Order) error {
    for _, i := range o.Items {
        if err := inventoryRequest(ctx, o, i, "release"); err != nil { return err }
    }
    _, err := db.UpdateOne(ctx, bson.M{"_id":o.ID, "status":"cancelled", "inventoryState":"release_pending"},
        bson.M{"$set":bson.M{"inventoryState":"released"}})
    return err
}

func processInventory(ctx context.Context, db *mongo.Collection) {
    // Load work from Cosmos; queue settlement does not lose inventory work.
    query, cancel := context.WithTimeout(ctx, 15*time.Second)
    cursor, err := db.Find(query, bson.M{"inventoryState":bson.M{"$in":[]string{"reserving","release_pending"}}})
    if err != nil {
        cancel()
        log.Print("Inventory work lookup failed; retry scheduled")
        return
    }
    var orders []Order
    err = cursor.All(query, &orders)
    _ = cursor.Close(query)
    cancel()
    if err != nil {
        log.Print("Inventory work read failed; retry scheduled")
        return
    }
    for _, o := range orders {
        if ctx.Err() != nil { return }
        work, done := context.WithTimeout(ctx, 3*time.Minute)
        err = nil
        switch {
        case o.Status == "reserving" && o.InventoryState == "reserving":
            err = reserveOrder(work, db, o)
        case o.Status == "cancelled" && o.InventoryState == "release_pending":
            err = releaseOrder(work, db, o)
        }
        done()
        if err != nil { log.Printf("Inventory work pending for order %s; retry scheduled", o.ID) }
    }
}

func inventoryLoop(ctx context.Context, db *mongo.Collection) {
    ticker := time.NewTicker(2*time.Second)
    defer ticker.Stop()
    for {
        processInventory(ctx, db)
        select {
        case <-ctx.Done(): return
        case <-ticker.C:
        }
    }
}
