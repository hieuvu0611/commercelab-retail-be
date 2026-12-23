package shipment

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
)

func createdEvent(s Shipment) events.DomainEvent {
	return events.DomainEvent{EventID: "evt-created-" + s.ShipmentID, EventType: events.EventShipmentCreated, AggregateType: "Shipment", AggregateID: s.ShipmentID, OccurredAt: now, Payload: map[string]any{"orderId": s.OrderID}}
}

// runStoreContract holds for every Store; outboxTypes lists the event types stored for a shipment.
func runStoreContract(t *testing.T, store Store, uniq func(string) string, outboxTypes func(shipmentID string) []string) {
	ctx := context.Background()
	newShipment := func(order string) Shipment {
		s, err := New(order, "user-1", "WH-HCM-01", []Item{{SkuID: "SKU-A", Quantity: 2}, {SkuID: "SKU-B", Quantity: 1}}, now)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	t.Run("create stores the parcel with its lines and one event", func(t *testing.T) {
		s := newShipment(uniq("O"))
		stored, created, err := store.Create(ctx, s, uniq("evt"), createdEvent(s))
		if err != nil || !created {
			t.Fatalf("create = %v, %v", created, err)
		}
		got, err := store.Get(ctx, stored.ShipmentID)
		if err != nil || got.OrderID != s.OrderID || got.UserID != "user-1" || got.WarehouseID != "WH-HCM-01" || len(got.Items) != 2 || got.Status != StatusPendingPick {
			t.Fatalf("get = %+v, %v", got, err)
		}
		byOrder, err := store.GetByOrder(ctx, s.OrderID)
		if err != nil || byOrder.ShipmentID != s.ShipmentID {
			t.Fatalf("by order = %+v, %v", byOrder, err)
		}
		if types := outboxTypes(s.ShipmentID); len(types) != 1 || types[0] != events.EventShipmentCreated {
			t.Fatalf("outbox = %v", types)
		}
	})

	t.Run("the due date is stored and survives later changes", func(t *testing.T) {
		s := newShipment(uniq("O")).DueWithin(48 * time.Hour)
		if _, _, err := store.Create(ctx, s, uniq("evt"), createdEvent(s)); err != nil {
			t.Fatal(err)
		}
		scanned, err := s.Scan("SKU-A", 1, now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Save(ctx, scanned, s.Version); err != nil {
			t.Fatal(err)
		}
		got, err := store.Get(ctx, s.ShipmentID)
		if err != nil || !got.DueAt.Equal(now.Add(48*time.Hour)) {
			t.Fatalf("due = %v, %v; want %v", got.DueAt, err, now.Add(48*time.Hour))
		}
	})

	t.Run("delivery attempts and a returned parcel are stored and number the next case", func(t *testing.T) {
		s := newShipment(uniq("O"))
		_, _, _ = store.Create(ctx, s, uniq("evt"), createdEvent(s))
		failed := s
		failed.Status, failed.Version = StatusDeliveryFailed, 2
		if err := store.Save(ctx, failed, 1); err != nil {
			t.Fatal(err)
		}
		again, err := failed.Redeliver(now)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Save(ctx, again, failed.Version); err != nil {
			t.Fatal(err)
		}
		got, err := store.Get(ctx, s.ShipmentID)
		if err != nil || got.DeliveryAttempts != 2 || got.Status != StatusInTransit {
			t.Fatalf("stored = %+v, %v", got, err)
		}
		if id := NewCase(got, CaseDeliveryFailed, "", 0, "nobody home", now).CaseID; id != "CASE-"+s.ShipmentID+"-DELIVERY_FAILED-2" {
			t.Fatalf("case id = %s", id)
		}
	})

	t.Run("a stopped parcel created before the order's event stays stopped and the late event adds nothing", func(t *testing.T) {
		s := newShipment(uniq("O"))
		stopped := s
		stopped.Status = StatusStoppedForCancel
		if got, created, err := store.Create(ctx, stopped, uniq("evt"), createdEvent(s)); err != nil || !created || got.Status != StatusStoppedForCancel {
			t.Fatalf("create stopped = %+v %v %v", got, created, err)
		}
		got, created, err := store.Create(ctx, s, uniq("evt"), createdEvent(s)) // the late order.confirmed
		if err != nil || created || got.Status != StatusStoppedForCancel {
			t.Fatalf("late create = %+v created=%v %v, want the stopped parcel back", got, created, err)
		}
		if types := outboxTypes(s.ShipmentID); len(types) != 1 {
			t.Fatalf("outbox = %v, the late event must add none", types)
		}
	})

	t.Run("a stop request is stored with the shipment and one stop wins a version race", func(t *testing.T) {
		s := newShipment(uniq("O"))
		_, _, _ = store.Create(ctx, s, uniq("evt"), createdEvent(s))
		picking, _ := s.Scan("SKU-A", 1, now)
		if err := store.Save(ctx, picking, 1); err != nil {
			t.Fatal(err)
		}
		requested, outcome := picking.StopForCancel(now)
		if outcome != StopRequested {
			t.Fatalf("outcome = %s", outcome)
		}
		if err := store.Save(ctx, requested, picking.Version); err != nil {
			t.Fatal(err)
		}
		got, err := store.Get(ctx, s.ShipmentID)
		if err != nil || got.StopRequestedAt == nil || got.Status != StatusPicking {
			t.Fatalf("stored = %+v %v, want the request kept", got, err)
		}
		// Confirm-stop and a scan both read the same version: exactly one can save.
		confirmed, err := got.ConfirmStop(now)
		if err != nil {
			t.Fatal(err)
		}
		scanned, _ := got.Scan("SKU-A", 1, now)
		var wins atomic.Int64
		var wg sync.WaitGroup
		for _, next := range []Shipment{confirmed, scanned} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := store.Save(ctx, next, got.Version); err == nil {
					wins.Add(1)
				} else if !errors.Is(err, ErrStaleVersion) {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		if wins.Load() != 1 {
			t.Fatalf("%d saves won the version race, want 1", wins.Load())
		}
	})

	t.Run("the same event twice creates one shipment and one event", func(t *testing.T) {
		s := newShipment(uniq("O"))
		evt := uniq("evt")
		if _, created, err := store.Create(ctx, s, evt, createdEvent(s)); err != nil || !created {
			t.Fatalf("first = %v, %v", created, err)
		}
		again, created, err := store.Create(ctx, s, evt, createdEvent(s))
		if err != nil || created || again.ShipmentID != s.ShipmentID {
			t.Fatalf("second = %+v, %v, %v", again, created, err)
		}
		if n := len(outboxTypes(s.ShipmentID)); n != 1 {
			t.Fatalf("outbox rows = %d", n)
		}
	})

	t.Run("closing a case is repeatable and ignores unknown ids", func(t *testing.T) {
		s := newShipment(uniq("O"))
		stored, _, err := store.Create(ctx, s, uniq("evt"), createdEvent(s))
		if err != nil {
			t.Fatal(err)
		}
		c := NewCase(stored, CaseDeliveryFailed, "", 0, "absent", now)
		if err := store.SaveWith(ctx, stored, stored.Version, SaveOptions{Case: &c}); err != nil {
			t.Fatal(err)
		}
		if got, err := store.GetCase(ctx, c.CaseID); err != nil || got.Status != CaseOpen || got.OrderID != stored.OrderID {
			t.Fatalf("get case = %+v, %v", got, err)
		}
		if _, err := store.GetCase(ctx, uniq("CASE-UNKNOWN")); !errors.Is(err, ErrNotFound) {
			t.Fatalf("unknown case = %v", err)
		}
		for _, id := range []string{c.CaseID, c.CaseID, uniq("CASE-UNKNOWN")} {
			if err := store.CloseCase(ctx, id); err != nil {
				t.Fatal(err)
			}
		}
		all, _, err := store.ListCases(ctx, CaseFilter{AllWarehouses: true, Limit: 1000})
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(all, func(got Case) bool { return got.CaseID == c.CaseID })
		if at < 0 || all[at].Status != CaseClosed || all[at].SkuBlocked {
			t.Fatalf("cases = %+v", all)
		}
	})

	t.Run("another event id for the same order creates nothing", func(t *testing.T) {
		s := newShipment(uniq("O"))
		_, _, _ = store.Create(ctx, s, uniq("evt"), createdEvent(s))
		_, created, err := store.Create(ctx, s, uniq("evt"), createdEvent(s))
		if err != nil || created {
			t.Fatalf("created = %v, %v", created, err)
		}
	})

	t.Run("twenty concurrent deliveries create one shipment", func(t *testing.T) {
		s := newShipment(uniq("O"))
		evt := uniq("evt")
		var wg sync.WaitGroup
		var made atomic.Int64
		for range 20 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, created, err := store.Create(ctx, s, evt, createdEvent(s)); err == nil && created {
					made.Add(1)
				} else if err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		if made.Load() != 1 || len(outboxTypes(s.ShipmentID)) != 1 {
			t.Fatalf("created %d times, outbox %v", made.Load(), outboxTypes(s.ShipmentID))
		}
	})

	t.Run("save is a compare-and-set on the version and keeps pick progress", func(t *testing.T) {
		s := newShipment(uniq("O"))
		stored, _, _ := store.Create(ctx, s, uniq("evt"), createdEvent(s))
		picked, err := stored.Scan("SKU-A", 2, now)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Save(ctx, picked, stored.Version); err != nil {
			t.Fatal(err)
		}
		got, _ := store.Get(ctx, s.ShipmentID)
		if got.Version != 2 || got.Status != StatusPicking || got.Items[0].PickedQuantity != 2 {
			t.Fatalf("saved = %+v", got)
		}
		if err := store.Save(ctx, picked, stored.Version); !errors.Is(err, ErrStaleVersion) {
			t.Fatalf("stale save err = %v", err)
		}
		ghost := newShipment(uniq("O"))
		if err := store.Save(ctx, ghost, 1); !errors.Is(err, ErrNotFound) {
			t.Fatalf("ghost save err = %v", err)
		}
	})

	t.Run("a handover is stored with its time and its event", func(t *testing.T) {
		s := newShipment(uniq("O"))
		stored, _, _ := store.Create(ctx, s, uniq("evt"), createdEvent(s))
		cur := stored
		for _, step := range []func(Shipment) (Shipment, error){
			func(x Shipment) (Shipment, error) { return x.Scan("SKU-A", 2, now) },
			func(x Shipment) (Shipment, error) { return x.Scan("SKU-B", 1, now) },
			func(x Shipment) (Shipment, error) { return x.Pack(now) },
			func(x Shipment) (Shipment, error) { return x.Handover(now) },
		} {
			next, err := step(cur)
			if err != nil {
				t.Fatal(err)
			}
			var ev []events.DomainEvent
			if next.Status == StatusHandedOver {
				ev = append(ev, events.DomainEvent{EventID: uniq("evt-h"), EventType: events.EventShipmentHandedOver, AggregateType: "Shipment", AggregateID: s.ShipmentID, OccurredAt: now, Payload: map[string]any{}})
			}
			if err := store.Save(ctx, next, cur.Version, ev...); err != nil {
				t.Fatal(err)
			}
			cur = next
		}
		got, _ := store.Get(ctx, s.ShipmentID)
		if got.Status != StatusHandedOver || got.HandedOverAt == nil || !got.HandedOverAt.Equal(now) {
			t.Fatalf("stored = %+v", got)
		}
		if types := outboxTypes(s.ShipmentID); len(types) != 2 || types[1] != events.EventShipmentHandedOver {
			t.Fatalf("outbox = %v", types)
		}
	})

	t.Run("a carrier event id is applied once, with the delivery fields stored", func(t *testing.T) {
		s := newShipment(uniq("O"))
		stored, _, _ := store.Create(ctx, s, uniq("evt"), createdEvent(s))
		cur := stored
		for _, step := range []func(Shipment) (Shipment, error){
			func(x Shipment) (Shipment, error) { return x.Scan("SKU-A", 2, now) },
			func(x Shipment) (Shipment, error) { return x.Scan("SKU-B", 1, now) },
			func(x Shipment) (Shipment, error) { return x.Pack(now) },
			func(x Shipment) (Shipment, error) { return x.Handover(now) },
		} {
			next, _ := step(cur)
			if err := store.Save(ctx, next, cur.Version); err != nil {
				t.Fatal(err)
			}
			cur = next
		}
		delivered, _ := cur.MarkDelivered(now)
		carrierID := uniq("carrier")
		if err := store.SaveCarrierEvent(ctx, delivered, cur.Version, carrierID); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveCarrierEvent(ctx, delivered, cur.Version, carrierID); !errors.Is(err, ErrDuplicateEvent) {
			t.Fatalf("repeat err = %v", err)
		}
		got, _ := store.Get(ctx, s.ShipmentID)
		if got.Status != StatusDelivered || got.DeliveredAt == nil || got.ReturnWindowEndsAt == nil || !got.ReturnWindowEndsAt.Equal(now.Add(ReturnWindow)) || got.Items[0].DeliveredQuantity != 2 {
			t.Fatalf("stored = %+v", got)
		}
		// A failed save does not burn the carrier event id.
		failedID := uniq("carrier")
		if err := store.SaveCarrierEvent(ctx, delivered, 1, failedID); !errors.Is(err, ErrStaleVersion) {
			t.Fatalf("stale err = %v", err)
		}
		if err := store.SaveCarrierEvent(ctx, delivered, delivered.Version, failedID); errors.Is(err, ErrDuplicateEvent) {
			t.Fatal("a rolled back save consumed the carrier event id")
		}
	})

	t.Run("a case is stored with the change, listed by scope, and opened once", func(t *testing.T) {
		wh := uniq("WH")
		s, _ := New(uniq("O"), "u", wh, []Item{{SkuID: "SKU-A", Quantity: 2}}, now)
		stored, _, _ := store.Create(ctx, s, uniq("evt"), createdEvent(s))
		blocked, err := stored.ReportShortage("SKU-A", 1, "shelf empty", now)
		if err != nil {
			t.Fatal(err)
		}
		c := NewCase(blocked, CasePickShortage, "SKU-A", 1, "shelf empty", now)
		if err := store.SaveWith(ctx, blocked, stored.Version, SaveOptions{Case: &c}); err != nil {
			t.Fatal(err)
		}
		got, _ := store.Get(ctx, s.ShipmentID)
		if got.Status != StatusPickBlocked || got.FailureReason != "shelf empty" {
			t.Fatalf("stored = %+v", got)
		}
		list, total, err := store.ListCases(ctx, CaseFilter{Warehouses: []string{wh}})
		if err != nil || total != 1 || list[0].CaseID != c.CaseID || list[0].Type != CasePickShortage || !list[0].SkuBlocked || list[0].Quantity != 1 {
			t.Fatalf("cases = %+v (%d), %v", list, total, err)
		}
		if _, total, _ := store.ListCases(ctx, CaseFilter{Warehouses: nil}); total != 0 {
			t.Fatalf("no scope listed %d cases", total)
		}
		if _, total, _ := store.ListCases(ctx, CaseFilter{Warehouses: []string{wh}, Type: CaseDeliveryFailed}); total != 0 {
			t.Fatalf("type filter listed %d cases", total)
		}
		// The same case id again opens nothing new.
		if err := store.SaveWith(ctx, blocked, blocked.Version, SaveOptions{Case: &c}); err != nil {
			t.Fatal(err)
		}
		if _, total, _ := store.ListCases(ctx, CaseFilter{Warehouses: []string{wh}}); total != 1 {
			t.Fatalf("%d cases after a repeat", total)
		}
	})

	t.Run("twenty concurrent saves of one version store exactly one", func(t *testing.T) {
		s := newShipment(uniq("O"))
		stored, _, _ := store.Create(ctx, s, uniq("evt"), createdEvent(s))
		next, _ := stored.Scan("SKU-B", 1, now)
		var wg sync.WaitGroup
		var won atomic.Int64
		for range 20 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := store.Save(ctx, next, stored.Version); err == nil {
					won.Add(1)
				} else if !errors.Is(err, ErrStaleVersion) {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		if won.Load() != 1 {
			t.Fatalf("%d saves won", won.Load())
		}
	})

	t.Run("list filters by status and warehouse scope and pages", func(t *testing.T) {
		wh := uniq("WH")
		mk := func(wh string) Shipment {
			s, _ := New(uniq("O"), "u", wh, []Item{{SkuID: "A", Quantity: 1}}, now)
			_, _, _ = store.Create(ctx, s, uniq("evt"), createdEvent(s))
			return s
		}
		a, b := mk(wh), mk(wh)
		mk(uniq("WH-OTHER"))
		got, total, err := store.List(ctx, Filter{Warehouses: []string{wh}})
		if err != nil || total != 2 || len(got) != 2 {
			t.Fatalf("scoped list = %d/%d, %v", len(got), total, err)
		}
		if _, total, _ := store.List(ctx, Filter{Warehouses: nil}); total != 0 {
			t.Fatalf("no scope listed %d", total)
		}
		page, total, _ := store.List(ctx, Filter{Warehouses: []string{wh}, Limit: 1, Offset: 1})
		if total != 2 || len(page) != 1 {
			t.Fatalf("page = %d/%d", len(page), total)
		}
		picked, _ := a.Scan("A", 1, now)
		_ = store.Save(ctx, picked, 1)
		onlyPicking, total, _ := store.List(ctx, Filter{Warehouses: []string{wh}, Status: StatusPicking})
		if total != 1 || onlyPicking[0].ShipmentID != a.ShipmentID || b.ShipmentID == a.ShipmentID {
			t.Fatalf("status filter = %+v", onlyPicking)
		}
		if _, total, _ := store.List(ctx, Filter{AllWarehouses: true}); total < 3 {
			t.Fatalf("all warehouses listed %d", total)
		}
	})

	t.Run("missing shipments are not found", func(t *testing.T) {
		if _, err := store.Get(ctx, "SHP-"+uniq("none")); !errors.Is(err, ErrNotFound) {
			t.Fatalf("get err = %v", err)
		}
		if _, err := store.GetByOrder(ctx, uniq("none")); !errors.Is(err, ErrNotFound) {
			t.Fatalf("by order err = %v", err)
		}
	})
}
