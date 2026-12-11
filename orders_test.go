package main

import (
    "testing"
    "time"
)

func TestAllowed(t *testing.T) {
    states := []string{"pending", "processing", "fulfilled", "cancelled", "unknown"}
    valid := map[[2]string]bool{
        {"pending", "processing"}: true,
        {"pending", "cancelled"}: true,
        {"processing", "fulfilled"}: true,
        {"processing", "cancelled"}: true,
    }
    for _, from := range states {
        for _, to := range states {
            if got, want := allowed(from, to), valid[[2]string{from, to}]; got != want {
                t.Errorf("allowed(%q, %q) = %v; want %v", from, to, got, want)
            }
        }
    }
}

func sampleCommand() Command {
    id := "b0a7a5de-8adf-4eac-ab12-765943221235"
    return Command{
        SchemaVersion: 1, EventType: "order_submitted", OrderID: id,
        Order: Order{
            ID: id, CustomerID: "b0a7a5de-8adf-4eac-ab12-765943221234",
            Status: "pending", CreatedAt: time.Now().UTC(), Currency: "CAD", Version: 1,
            SubtotalCents: 179998,
            Items: []Item{{LineItemID: "1", ProductID: 1, CategoryID: 1,
                SubcategoryID: 2, Quantity: 2, UnitPriceCents: 89999, LineTotalCents: 179998}},
        },
    }
}

func TestValidCommand(t *testing.T) {
    if err := valid(sampleCommand()); err != nil {
        t.Fatal(err)
    }
}

func TestInvalidCommands(t *testing.T) {
    cases := map[string]func(*Command){
        "wrong schema": func(c *Command) { c.SchemaVersion = 2 },
        "wrong event": func(c *Command) { c.EventType = "other" },
        "wrong order id": func(c *Command) { c.OrderID = "other" },
        "empty cart": func(c *Command) { c.Order.Items = nil },
        "bad quantity": func(c *Command) { c.Order.Items[0].Quantity = 0 },
        "bad line total": func(c *Command) { c.Order.Items[0].LineTotalCents = 1 },
        "bad subtotal": func(c *Command) { c.Order.SubtotalCents = 1 },
        "duplicate product": func(c *Command) { c.Order.Items = append(c.Order.Items, c.Order.Items[0]) },
        "wrong currency": func(c *Command) { c.Order.Currency = "USD" },
    }
    for name, change := range cases {
        t.Run(name, func(t *testing.T) {
            c := sampleCommand()
            change(&c)
            if valid(c) == nil { t.Fatal("accepted invalid command") }
        })
    }
}

func TestSameCart(t *testing.T) {
    a, b := sampleCommand().Order, sampleCommand().Order
    b.Items[0].UnitPriceCents = 1 // Price changes do not change cart identity.
    if !sameCart(a, b) { t.Fatal("same cart should be recognized") }
    b.Items[0].Quantity = 3
    if sameCart(a, b) { t.Fatal("different quantity should conflict") }
    b = sampleCommand().Order
    b.CustomerID = "different"
    if sameCart(a, b) { t.Fatal("different customer should conflict") }
}
