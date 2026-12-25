package orders

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/outbox"
)

func sampleOrder(id, user, quote string) Order {
	return Order{
		OrderID: id, UserID: user, QuoteID: quote, AddressID: "addr-1", WarehouseID: "WH-HCM-01",
		SubtotalVND: 700000, DiscountVND: 70000, ShippingFeeVND: 30000, TotalPayableVND: 660000,
		Items: []Item{
			{SkuID: "SKU-A", SkuName: "Backpack", Quantity: 2, UnitPriceVND: 300000, LineDiscountVND: 60000, AllocatedUnitPaidVND: 270000},
			{SkuID: "SKU-B", SkuName: "Bottle", Quantity: 1, UnitPriceVND: 100000, LineDiscountVND: 10000, AllocatedUnitPaidVND: 90000},
		},
	}
}

// runStoreContract is the behaviour every Store must have; the Postgres integration test runs it too.
func runStoreContract(t *testing.T, newStore func(t *testing.T) Store, uniq func(string) string) {
	ctx := context.Background()

	t.Run("creates a pending unpaid order with its items", func(t *testing.T) {
		s := newStore(t)
		user, key := uniq("u"), uniq("k")
		got, replayed, err := s.Create(ctx, key, HashIntent(user, "Q-1"), sampleOrder(uniq("O"), user, "Q-1"))
		if err != nil || replayed {
			t.Fatalf("Create = %v replayed=%v", err, replayed)
		}
		if got.Status != StatusPending || got.PaymentStatus != PaymentUnpaid || got.Version != 1 || len(got.Items) != 2 || got.TotalPayableVND != 660000 {
			t.Fatalf("created order = %+v", got)
		}
		read, err := s.Get(ctx, got.OrderID)
		if err != nil || read.UserID != user || read.Items[0].AllocatedUnitPaidVND != 270000 {
			t.Fatalf("Get = %+v, %v", read, err)
		}
	})

	t.Run("same key and same content replays the same order (SC04)", func(t *testing.T) {
		s := newStore(t)
		user, key := uniq("u"), uniq("k")
		first, _, _ := s.Create(ctx, key, HashIntent(user, "Q-1"), sampleOrder(uniq("O"), user, "Q-1"))
		second, replayed, err := s.Create(ctx, key, HashIntent(user, "Q-1"), sampleOrder(uniq("O"), user, "Q-1"))
		if err != nil || !replayed || second.OrderID != first.OrderID {
			t.Fatalf("replay = %+v replayed=%v err=%v, want order %s", second, replayed, err, first.OrderID)
		}
		found, ok, err := s.Lookup(ctx, user, key, HashIntent(user, "Q-1"))
		if err != nil || !ok || found.OrderID != first.OrderID {
			t.Fatalf("Lookup = %+v ok=%v err=%v", found, ok, err)
		}
	})

	t.Run("same key with different content conflicts (SC04)", func(t *testing.T) {
		s := newStore(t)
		user, key := uniq("u"), uniq("k")
		if _, _, err := s.Create(ctx, key, HashIntent(user, "Q-1"), sampleOrder(uniq("O"), user, "Q-1")); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.Create(ctx, key, HashIntent(user, "Q-2"), sampleOrder(uniq("O"), user, "Q-2")); !errors.Is(err, ErrIdempotencyConflict) {
			t.Fatalf("Create with other quote = %v, want conflict", err)
		}
		if _, _, err := s.Lookup(ctx, user, key, HashIntent(user, "Q-2")); !errors.Is(err, ErrIdempotencyConflict) {
			t.Fatalf("Lookup with other quote = %v, want conflict", err)
		}
	})

	t.Run("an unknown key is not found and another customer's key is independent", func(t *testing.T) {
		s := newStore(t)
		a, b, key := uniq("ua"), uniq("ub"), uniq("k")
		if _, ok, err := s.Lookup(ctx, a, key, HashIntent(a, "Q-1")); ok || err != nil {
			t.Fatalf("Lookup of new key = %v, %v", ok, err)
		}
		first, _, _ := s.Create(ctx, key, HashIntent(a, "Q-1"), sampleOrder(uniq("O"), a, "Q-1"))
		other, replayed, err := s.Create(ctx, key, HashIntent(b, "Q-1"), sampleOrder(uniq("O"), b, "Q-1"))
		if err != nil || replayed || other.OrderID == first.OrderID {
			t.Fatalf("other customer's create = %+v replayed=%v err=%v", other, replayed, err)
		}
	})

	t.Run("20 concurrent duplicates produce one order", func(t *testing.T) {
		s := newStore(t)
		user, key := uniq("u"), uniq("k")
		var wg sync.WaitGroup
		ids := make(chan string, 20)
		errs := make(chan error, 20)
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				o, _, err := s.Create(ctx, key, HashIntent(user, "Q-1"), sampleOrder(fmt.Sprintf("%s-%d", uniq("O"), i), user, "Q-1"))
				if err != nil {
					errs <- err
					return
				}
				ids <- o.OrderID
			}(i)
		}
		wg.Wait()
		close(ids)
		close(errs)
		for err := range errs {
			t.Fatalf("concurrent Create: %v", err)
		}
		distinct := map[string]bool{}
		for id := range ids {
			distinct[id] = true
		}
		if len(distinct) != 1 {
			t.Fatalf("got %d distinct orders, want 1", len(distinct))
		}
	})

	t.Run("transition is compare-and-set", func(t *testing.T) {
		s := newStore(t)
		user := uniq("u")
		o, _, _ := s.Create(ctx, uniq("k"), HashIntent(user, "Q-1"), sampleOrder(uniq("O"), user, "Q-1"))
		moved, err := s.Transition(ctx, o.OrderID, StatusPending, "RESERVED", "PROCESSING", "")
		if err != nil || moved.Status != "RESERVED" || moved.PaymentStatus != "PROCESSING" || moved.Version != 2 {
			t.Fatalf("Transition = %+v, %v", moved, err)
		}
		if _, err := s.Transition(ctx, o.OrderID, StatusPending, "FAILED_CLOSED", "FAILED", "X"); !errors.Is(err, ErrStaleState) {
			t.Fatalf("stale Transition = %v, want ErrStaleState", err)
		}
		if _, err := s.Transition(ctx, "O-missing", StatusPending, "RESERVED", "PROCESSING", ""); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Transition of missing order = %v, want ErrNotFound", err)
		}
		if _, err := s.Get(ctx, "O-missing"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Get of missing order = %v, want ErrNotFound", err)
		}
	})
}

func runQueryContract(t *testing.T, newStore func(t *testing.T) Store, uniq func(string) string) {
	ctx := context.Background()
	s := newStore(t)
	user, other := uniq("u"), uniq("u")
	var ids []string
	for i := 0; i < 3; i++ {
		o, _, err := s.Create(ctx, uniq("k"), HashIntent(user, uniq("Q")), sampleOrder(uniq("O"), user, uniq("Q")))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, o.OrderID)
	}
	if _, _, err := s.Create(ctx, uniq("k"), HashIntent(other, "Q-x"), sampleOrder(uniq("O"), other, "Q-x")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Transition(ctx, ids[0], StatusPending, "RESERVED", "PROCESSING", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Transition(ctx, ids[1], StatusPending, "FAILED_CLOSED", "UNPAID", "OUT_OF_STOCK"); err != nil {
		t.Fatal(err)
	}

	all, total, err := s.Query(ctx, Filter{UserID: user})
	if err != nil || total != 3 || len(all) != 3 {
		t.Fatalf("all = %d total=%d %v", len(all), total, err)
	}
	if all[0].OrderID != ids[2] || all[2].OrderID != ids[0] {
		t.Fatalf("order = %s %s %s, want newest first", all[0].OrderID, all[1].OrderID, all[2].OrderID)
	}
	if len(all[0].Items) != 0 || all[0].ItemCount != 3 {
		t.Fatalf("a list carries the item count (2 + 1 = 3) and no items: %+v", all[0])
	}
	page, total, _ := s.Query(ctx, Filter{UserID: user, Limit: 2, Offset: 2})
	if total != 3 || len(page) != 1 || page[0].OrderID != ids[0] {
		t.Fatalf("page = %+v total=%d", page, total)
	}
	held, _, _ := s.Query(ctx, Filter{UserID: user, Statuses: []string{"RESERVED", "UNKNOWN_HOLD"}})
	if len(held) != 1 || held[0].OrderID != ids[0] {
		t.Fatalf("held = %+v", held)
	}
	if wh, _, _ := s.Query(ctx, Filter{UserID: user, WarehouseIDs: []string{"WH-HCM-01"}}); len(wh) != 3 {
		t.Fatalf("own warehouse = %d", len(wh))
	}
	if wh, _, _ := s.Query(ctx, Filter{UserID: user, WarehouseIDs: []string{"WH-HN-01"}}); len(wh) != 0 {
		t.Fatalf("other warehouse = %d", len(wh))
	}
	failed, _, _ := s.Query(ctx, Filter{UserID: user, FailureCode: "OUT_OF_STOCK"})
	if len(failed) != 1 || failed[0].OrderID != ids[1] {
		t.Fatalf("failed = %+v", failed)
	}
	future := time.Now().Add(time.Hour)
	if before, _, _ := s.Query(ctx, Filter{UserID: user, UpdatedBefore: future}); len(before) != 3 {
		t.Fatalf("updated before the future = %d", len(before))
	}
	if after, _, _ := s.Query(ctx, Filter{UserID: user, UpdatedAfter: future}); len(after) != 0 {
		t.Fatalf("updated after the future = %d", len(after))
	}
	if before, _, _ := s.Query(ctx, Filter{UserID: user, UpdatedBefore: time.Now().Add(-time.Hour)}); len(before) != 0 {
		t.Fatalf("updated before an hour ago = %d", len(before))
	}
}

func runOutboxContract(t *testing.T, newStore func(t *testing.T) Store, uniq func(string) string, eventTypes func(s Store, orderID string) []string) {
	ctx := context.Background()
	s := newStore(t)
	user := uniq("u")
	id := uniq("O")
	ev := func(typ string) events.DomainEvent {
		return outbox.NewEvent(typ, "Order", id, time.Now(), map[string]any{"orderId": id})
	}
	key := uniq("k")

	o, _, err := s.Create(ctx, key, HashIntent(user, "Q-1"), sampleOrder(id, user, "Q-1"), ev("order.created.v1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, replayed, _ := s.Create(ctx, key, HashIntent(user, "Q-1"), sampleOrder(uniq("O"), user, "Q-1"), ev("order.created.v1")); !replayed {
		t.Fatal("expected a replay")
	}
	if got := eventTypes(s, o.OrderID); fmt.Sprint(got) != "[order.created.v1]" {
		t.Fatalf("after create and replay: %v, want one created event", got)
	}
	if _, err := s.Transition(ctx, id, StatusPending, "FAILED_CLOSED", "UNPAID", "OUT_OF_STOCK", ev("order.failed.v1")); err != nil {
		t.Fatal(err)
	}
	// A refused transition writes nothing.
	if _, err := s.Transition(ctx, id, StatusPending, "RESERVED", "PROCESSING", "", ev("order.confirmed.v1")); !errors.Is(err, ErrStaleState) {
		t.Fatalf("stale transition = %v", err)
	}
	if got := eventTypes(s, id); fmt.Sprint(got) != "[order.created.v1 order.failed.v1]" {
		t.Fatalf("events = %v", got)
	}
}

func TestMemoryStoreOutbox(t *testing.T) {
	var n int
	runOutboxContract(t, func(*testing.T) Store { return NewMemoryStore() }, func(p string) string { n++; return fmt.Sprintf("%s-%d", p, n) },
		func(s Store, orderID string) []string {
			var out []string
			for _, e := range s.(*MemoryStore).Outbox() {
				if e.AggregateID == orderID {
					out = append(out, e.EventType)
				}
			}
			return out
		})
}

func TestMemoryStoreQuery(t *testing.T) {
	var n int
	runQueryContract(t, func(*testing.T) Store { return NewMemoryStore() }, func(p string) string { n++; return fmt.Sprintf("%s-%d", p, n) })
}

func runCaptureContract(t *testing.T, newStore func(t *testing.T) Store, uniq func(string) string) {
	ctx := context.Background()
	s := newStore(t)
	user := uniq("u")
	o, _, _ := s.Create(ctx, uniq("k"), HashIntent(user, "Q-1"), sampleOrder(uniq("O"), user, "Q-1"))
	if o.CapturedVND != 0 || o.RefundPendingVND != 0 {
		t.Fatalf("new order = %+v", o)
	}
	for i := 0; i < 2; i++ { // setting the same amounts again changes nothing
		if err := s.RecordCapture(ctx, o.OrderID, 660000, 660000); err != nil {
			t.Fatalf("RecordCapture: %v", err)
		}
	}
	got, _ := s.Get(ctx, o.OrderID)
	if got.CapturedVND != 660000 || got.RefundPendingVND != 660000 {
		t.Fatalf("order = %+v", got)
	}
	if err := s.RecordCapture(ctx, "O-missing", 1, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing order = %v", err)
	}
	// A payout moves the amount from owed to refunded, in absolute values (so a repeat changes nothing).
	for i := 0; i < 2; i++ {
		if err := s.RecordRefund(ctx, o.OrderID, 660000, 0, "REFUNDED"); err != nil {
			t.Fatalf("RecordRefund: %v", err)
		}
	}
	got, _ = s.Get(ctx, o.OrderID)
	if got.RefundedVND != 660000 || got.RefundPendingVND != 0 || got.PaymentStatus != "REFUNDED" || got.CapturedVND != 660000 {
		t.Fatalf("after the payout = %+v", got)
	}
	if err := s.RecordRefund(ctx, "O-missing", 1, 0, "REFUNDED"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing order = %v", err)
	}
	if err := s.RecordRefund(ctx, o.OrderID, 200000, 460000, "PARTIALLY_REFUNDED"); err != nil {
		t.Fatalf("older payout = %v", err)
	}
	if err := s.RecordCapture(ctx, o.OrderID, 660000, 660000); err != nil {
		t.Fatalf("late capture = %v", err)
	}
	if _, err := s.Transition(ctx, o.OrderID, got.Status, got.Status, "REFUND_PENDING", ""); err != nil {
		t.Fatalf("stale status write = %v", err)
	}
	late, _ := s.Get(ctx, o.OrderID)
	if late.RefundedVND != 660000 || late.RefundPendingVND != 0 || late.PaymentStatus != "REFUNDED" {
		t.Fatalf("after late messages = %+v", late)
	}
}

func runClaimContract(t *testing.T, newStore func(t *testing.T) Store, uniq func(string) string) {
	ctx := context.Background()
	s := newStore(t)
	user := uniq("u")
	o, _, err := s.Create(ctx, uniq("k"), HashIntent(user, "Q-1"), sampleOrder(uniq("O"), user, "Q-1"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Claim(ctx, o.OrderID, StatusPending, "", "FAILED_CLOSED", "OUT_OF_STOCK"); err != nil {
		t.Fatalf("first claim = %v", err)
	}
	if err := s.Claim(ctx, o.OrderID, StatusPending, "", "FAILED_CLOSED", "OUT_OF_STOCK"); err != nil {
		t.Fatalf("same claim again = %v", err)
	}
	if err := s.Claim(ctx, o.OrderID, StatusPending, "", "CONFIRMED", ""); !errors.Is(err, ErrStaleState) {
		t.Fatalf("other claim = %v", err)
	}
	if _, err := s.Transition(ctx, o.OrderID, StatusPending, "CONFIRMED", "CAPTURED", ""); !errors.Is(err, ErrStaleState) {
		t.Fatalf("transition against the claim = %v", err)
	}
	got, _ := s.Get(ctx, o.OrderID)
	if got.SettlingTo != "FAILED_CLOSED" || got.FailureCode != "OUT_OF_STOCK" || !got.UpdatedAt.Equal(o.UpdatedAt) {
		t.Fatalf("claimed order = %+v", got)
	}
	closed, err := s.Transition(ctx, o.OrderID, StatusPending, "FAILED_CLOSED", "UNPAID", "OUT_OF_STOCK")
	if err != nil || closed.SettlingTo != "" {
		t.Fatalf("close = %+v %v", closed, err)
	}
	if err := s.Claim(ctx, "O-missing", StatusPending, "", "CONFIRMED", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing = %v", err)
	}
}

func TestMemoryStoreCapture(t *testing.T) {
	var n int
	runCaptureContract(t, func(*testing.T) Store { return NewMemoryStore() }, func(p string) string { n++; return fmt.Sprintf("%s-%d", p, n) })
}

func TestMemoryStoreClaim(t *testing.T) {
	var n int
	runClaimContract(t, func(*testing.T) Store { return NewMemoryStore() }, func(p string) string { n++; return fmt.Sprintf("%s-%d", p, n) })
}

func TestMemoryStoreContract(t *testing.T) {
	var n int
	var mu sync.Mutex
	runMetricsContract(t, func(*testing.T) Store { return NewMemoryStore() }, sequence(), func(_ *testing.T, s Store, orderID string, at time.Time) {
		memory := s.(*MemoryStore)
		order := memory.orders[orderID]
		order.CreatedAt = at
		memory.orders[orderID] = order
	})
	runStoreContract(t, func(*testing.T) Store { return NewMemoryStore() }, func(p string) string {
		mu.Lock()
		defer mu.Unlock()
		n++
		return fmt.Sprintf("%s-%d", p, n)
	})
}

func TestHashIntentDependsOnUserAndQuote(t *testing.T) {
	if HashIntent("u1", "Q-1") == HashIntent("u1", "Q-2") || HashIntent("u1", "Q-1") == HashIntent("u2", "Q-1") {
		t.Fatal("hash must change with the quote and the user")
	}
}

func runPOSChannelContract(t *testing.T, newStore func(t *testing.T) Store, uniq func(string) string) {
	ctx := context.Background()
	s := newStore(t)
	cashier := uniq("cashier")
	posID := uniq("ord-pos")
	onlineID := uniq("O")

	posOrder := Order{
		OrderID: posID, UserID: cashier, Channel: ChannelPOS, ReceiptNumber: "POS-HCM-TEST01",
		WarehouseID: "WH-HCM-01", Status: StatusDeliveryComplete, PaymentMethod: "POS_CASH", PaymentStatus: PaymentCollected,
		SubtotalVND: 300000, TotalPayableVND: 300000, CapturedVND: 300000, CashReceivedVND: 500000, ChangeDueVND: 200000,
		CustomerNote: "Walk-in",
		Items:        []Item{{SkuID: "SKU-A", SkuName: "Backpack", Quantity: 1, UnitPriceVND: 300000, AllocatedUnitPaidVND: 300000}},
	}
	stored, replayed, err := s.Create(ctx, uniq("k-pos"), HashIntent(cashier, "pos-1"), posOrder)
	if err != nil || replayed {
		t.Fatalf("create POS order = %v replayed=%v", err, replayed)
	}
	if stored.Channel != ChannelPOS || stored.ReceiptNumber != "POS-HCM-TEST01" || stored.CashReceivedVND != 500000 || stored.ChangeDueVND != 200000 || stored.CustomerNote != "Walk-in" {
		t.Fatalf("unexpected POS order fields: %+v", stored)
	}
	if _, _, err := s.Create(ctx, uniq("k-onl"), HashIntent(cashier, "Q-1"), sampleOrder(onlineID, cashier, "Q-1")); err != nil {
		t.Fatal(err)
	}
	posList, total, err := s.Query(ctx, Filter{UserID: cashier, Channel: ChannelPOS, WarehouseIDs: []string{"WH-HCM-01"}})
	if err != nil || total != 1 || len(posList) != 1 || posList[0].OrderID != posID || posList[0].ItemCount != 1 {
		t.Fatalf("POS query = %+v total=%d err=%v", posList, total, err)
	}
}

func TestMemoryStorePOSChannel(t *testing.T) {
	var n int
	runPOSChannelContract(t, func(*testing.T) Store { return NewMemoryStore() }, func(p string) string { n++; return fmt.Sprintf("%s-%d", p, n) })
}

func sequence() func(string) string {
	n := 0
	return func(p string) string {
		n++
		return fmt.Sprintf("%s-%d", p, n)
	}
}
