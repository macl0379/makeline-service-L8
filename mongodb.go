package main

import (
    "context"
    "errors"
    "reflect"
    "sort"
    "time"

    "go.mongodb.org/mongo-driver/v2/bson"
    "go.mongodb.org/mongo-driver/v2/mongo"
    "go.mongodb.org/mongo-driver/v2/mongo/options"
)

var errConflict = errors.New("order conflict")

// On a duplicate command the first accepted snapshot wins. Compare customer's
// cart identity, not the time or price (which may change between retries).
func sameCart(a,b Order) bool {
    if a.CustomerID != b.CustomerID { return false }
    type pair struct { ID, Quantity int }
    pairs := func(o Order) []pair {
        result := make([]pair,0,len(o.Items))
        for _, i := range o.Items { result = append(result,pair{i.ProductID,i.Quantity}) }
        sort.Slice(result,func(i,j int) bool { return result[i].ID<result[j].ID })
        return result
    }
    return reflect.DeepEqual(pairs(a),pairs(b))
}
func persist(ctx context.Context, db *mongo.Collection, o Order) error {
    o.Status, o.Version, o.AnalyticsPending = "reserving", 1, false
    o.InventoryState = "reserving"
    o.ProcessingAt, o.FulfilledAt, o.CancelledAt = nil,nil,nil
    _, err := db.InsertOne(ctx,o)
    if !mongo.IsDuplicateKeyError(err) { return err }
    var old Order
    if err := db.FindOne(ctx,bson.M{"_id":o.ID}).Decode(&old); err != nil { return err }
    if !sameCart(old,o) { return errConflict }
    return nil
}
func transition(ctx context.Context, db *mongo.Collection, id,to string, version int) (Order,error) {
    var o Order
    if err := db.FindOne(ctx,bson.M{"_id":id}).Decode(&o); err != nil { return o,err }
    if o.Version != version || !allowed(o.Status,to) { return o,errConflict }
    now := time.Now().UTC()
    set := bson.M{"status":to}
    switch to {
    case "processing": set["processingAt"] = now
    case "cancelled":
        set["cancelledAt"] = now
        // Orders created before the inventory upgrade have no reservation to release.
        if o.InventoryState == "reserved" { set["inventoryState"] = "release_pending" }
    case "fulfilled":
        set["fulfilledAt"] = now
        set["analyticsPending"] = true
    }
    err := db.FindOneAndUpdate(ctx,
        bson.M{"_id":id,"version":version,"status":o.Status},
        bson.M{"$set":set,"$inc":bson.M{"version":1}},
        options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&o)
    if errors.Is(err,mongo.ErrNoDocuments) { return o,errConflict }
    return o,err
}
