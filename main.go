package main

import (
    "context"
    "encoding/json"
    "errors"
    "log"
    "net/http"
    "os"
    "os/signal"
    "strings"
    "syscall"
    "time"

    "github.com/Azure/azure-sdk-for-go/sdk/messaging/azeventhubs"
    "github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"
    "go.mongodb.org/mongo-driver/v2/bson"
    "go.mongodb.org/mongo-driver/v2/mongo"
    "go.mongodb.org/mongo-driver/v2/mongo/options"
)

func env(key,fallback string) string { if v:=os.Getenv(key); v!="" { return v }; return fallback }
func must(key string) string { v:=os.Getenv(key); if v=="" { log.Fatalf("%s not configured",key) }; return v }
func respond(w http.ResponseWriter,status int,body any) {
    w.Header().Set("Content-Type","application/json")
    w.WriteHeader(status)
    _=json.NewEncoder(w).Encode(body)
}
func failure(w http.ResponseWriter, err error) {
    status:=500
    if errors.Is(err,mongo.ErrNoDocuments) { status=404 }
    if errors.Is(err,errConflict) { status=409 }
    respond(w,status,map[string]string{"error":http.StatusText(status)})
}
func main() {
    ctx,stop:=signal.NotifyContext(context.Background(),os.Interrupt,syscall.SIGTERM)
    defer stop()
    client,err:=mongo.Connect(options.Client().ApplyURI(must("ORDER_DB_URI")))
    if err!=nil { log.Fatal("Mongo configuration failed") }
    defer client.Disconnect(context.Background())
    work,cancel:=context.WithTimeout(ctx,15*time.Second)
    err=client.Ping(work,nil); cancel()
    if err!=nil { log.Fatal("Mongo ping failed") }
    db:=client.Database(env("ORDER_DB_NAME","bestbuy")).Collection("orders")
    work,cancel=context.WithTimeout(ctx,20*time.Second)
    _,err=db.Indexes().CreateOne(work,mongo.IndexModel{Keys:bson.D{{Key:"createdAt",Value:-1}}}); cancel()
    if err!=nil { log.Fatal("Could not create order date index; check Cosmos collection and permissions") }
    bus,err:=azservicebus.NewClientFromConnectionString(must("SERVICE_BUS_LISTEN_CONNECTION_STRING"),nil)
    if err!=nil { log.Fatal("Service Bus configuration failed") }
    defer bus.Close(context.Background())
    receiver,err:=bus.NewReceiverForQueue(env("ORDER_QUEUE_NAME","orders"),nil)
    if err!=nil { log.Fatal("Receiver configuration failed") }
    defer receiver.Close(context.Background())
    go receiveLoop(ctx,receiver,db)
    go inventoryLoop(ctx,db)
    // Optional only during retail-only milestone. Enable before analytics tests.
    if conn:=os.Getenv("EVENT_HUB_CONNECTION_STRING"); conn!="" {
        hub:=env("EVENT_HUB_NAME","retail-events")
        if strings.Contains(strings.ToLower(conn),"entitypath=") { hub="" }
        producer,err:=azeventhubs.NewProducerClientFromConnectionString(conn,hub,nil)
        if err!=nil { log.Fatal("Event Hub configuration failed") }
        defer producer.Close(context.Background())
        go publishLoop(ctx,db,producer)
    }
    mux:=http.NewServeMux()
    mux.HandleFunc("GET /health",func(w http.ResponseWriter,r *http.Request) { respond(w,200,map[string]string{"status":"ok"}) })
    mux.HandleFunc("GET /ready",func(w http.ResponseWriter,r *http.Request) {
        c,cancel:=context.WithTimeout(r.Context(),3*time.Second); defer cancel()
        if err:=client.Ping(c,nil); err!=nil { respond(w,503,map[string]string{"error":"database unavailable"}); return }
        respond(w,200,map[string]string{"status":"ready"})
    })
    mux.HandleFunc("GET /orders",func(w http.ResponseWriter,r *http.Request) {
        c,cancel:=context.WithTimeout(r.Context(),10*time.Second); defer cancel()
        cursor,err:=db.Find(c,bson.M{"status":bson.M{"$ne":"reserving"}},options.Find().SetSort(bson.D{{Key:"createdAt",Value:-1}}).SetLimit(200))
        if err!=nil { failure(w,err); return }; defer cursor.Close(c)
        orders:=make([]Order,0)
        if err=cursor.All(c,&orders); err!=nil { failure(w,err);return }
        respond(w,200,orders)
    })
    mux.HandleFunc("GET /orders/{id}",func(w http.ResponseWriter,r *http.Request) {
        c,cancel:=context.WithTimeout(r.Context(),10*time.Second); defer cancel()
        var o Order
        if err:=db.FindOne(c,bson.M{"_id":r.PathValue("id"),"status":bson.M{"$ne":"reserving"}}).Decode(&o);err!=nil { failure(w,err);return }
        respond(w,200,o)
    })
    mux.HandleFunc("PATCH /orders/{id}/status",func(w http.ResponseWriter,r *http.Request) {
        var b struct { Status string `json:"status"`; Version int `json:"version"` }
        if json.NewDecoder(http.MaxBytesReader(w,r.Body,4096)).Decode(&b)!=nil || b.Version<1 {
            respond(w,400,map[string]string{"error":"Invalid status request"});return
        }
        c,cancel:=context.WithTimeout(r.Context(),10*time.Second);defer cancel()
        o,err:=transition(c,db,r.PathValue("id"),b.Status,b.Version)
        if err!=nil { failure(w,err);return };respond(w,200,o)
    })
    server:=&http.Server{Addr:":3001",Handler:mux,ReadHeaderTimeout:5*time.Second}
    go func(){ <-ctx.Done(); c,cancel:=context.WithTimeout(context.Background(),5*time.Second);defer cancel(); _=server.Shutdown(c) }()
    log.Print("Makeline listening on 3001")
    if err:=server.ListenAndServe();err!=nil && !errors.Is(err,http.ErrServerClosed) { log.Fatal(err) }
}
