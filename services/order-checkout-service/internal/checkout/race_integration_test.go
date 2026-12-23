//go:build integration

package checkout

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/db"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/orders"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/promotion"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/snapshot"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/voucher"
	"github.com/jackc/pgx/v5/pgxpool"
)

type shelfStock struct {
	mu            sync.Mutex
	state         map[string]string
	everCommitted bool
	onCommit      func()
	releaseFn     func() error
	onHandover    func()
	afterHandover func()
}

func (f *shelfStock) set(id, v string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.state == nil {
		f.state = map[string]string{}
	}
	f.state[id] = v
	if v == "COMMITTED" {
		f.everCommitted = true
	}
}

func (f *shelfStock) get(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state[id]
}

func (f *shelfStock) Reserve(_ context.Context, id, _ string, _ []StockLine) error {
	f.set(id, "RESERVED")
	return nil
}

func (f *shelfStock) Commit(_ context.Context, id string) error {
	if f.onCommit != nil {
		f.onCommit()
	}
	if f.get(id) == "RELEASED" {
		return ErrReservationLost
	}
	f.set(id, "COMMITTED")
	return nil
}

func (f *shelfStock) Release(_ context.Context, id string) error {
	if f.releaseFn != nil {
		if err := f.releaseFn(); err != nil {
			return err
		}
	}
	if f.get(id) == "HANDED_OVER" {
		return ErrStockHandedOver
	}
	f.set(id, "RELEASED")
	return nil
}

func (f *shelfStock) ExceptionHold(context.Context, string) error { return nil }

func (f *shelfStock) ReleaseCommitted(_ context.Context, id string) error {
	f.set(id, "RELEASED")
	return nil
}

func (f *shelfStock) Handover(_ context.Context, id, _ string) error {
	if f.onHandover != nil {
		f.onHandover()
	}
	if f.get(id) == "RELEASED" {
		return errors.New("reservation released")
	}
	f.set(id, "HANDED_OVER")
	if f.afterHandover != nil {
		f.afterHandover()
	}
	return nil
}

type flatPrices struct{}

func (flatPrices) GetSKUPrice(_ context.Context, skuID string) (SKUPricing, error) {
	return SKUPricing{SkuID: skuID, Name: skuID, UnitPriceVND: 100000}, nil
}

type gatedPayments struct {
	*fakePayments
	onClose func()
}

func (g *gatedPayments) CloseAttemptForCancel(ctx context.Context, attemptID string, keepVND int64) error {
	if g.onClose != nil {
		g.onClose()
	}
	return g.fakePayments.CloseAttemptForCancel(ctx, attemptID, keepVND)
}

func raceSetup(t *testing.T) (context.Context, *pgxpool.Pool, string) {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL_ORDERS")
	if dsn == "" {
		t.Skip("DATABASE_URL_ORDERS is not set; run `make test-integration`")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	pool, err := db.ConnectPostgres(ctx, dsn)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(pool.Close)
	user := fmt.Sprintf("it-race-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM orders.idempotency_keys WHERE user_id = $1`, user)
		_, _ = pool.Exec(bg, `DELETE FROM orders.outbox_events WHERE payload->>'userId' = $1 OR payload->>'cashierId' = $1`, user)
		_, _ = pool.Exec(bg, `DELETE FROM orders.orders WHERE user_id = $1`, user)
	})
	return ctx, pool, user
}

func replica(pool *pgxpool.Pool, user string, stock Stock, payments Payments, clock func() time.Time) *Service {
	quotes := &fakeQuotes{quote: sc01Quote()}
	quotes.quote.UserID, quotes.quote.VoucherCode = user, ""
	return New(Deps{Orders: orders.NewPostgresStore(pool), Quotes: quotes, Catalog: flatPrices{}, Stock: stock, Payments: payments,
		Vouchers: voucher.NewPostgresStore(pool), Addresses: &fakeAddresses{}, Snapshots: snapshot.NewMemoryStore(),
		Fulfillment: &fakeFulfillment{result: StopStopped}, WarehouseID: "WH-HCM-01"}).WithClock(clock)
}

func atTestTime() time.Time { return now }

func placeRace(t *testing.T, ctx context.Context, s *Service, user string) orders.Order {
	t.Helper()
	o, _, err := s.Place(ctx, Principal{UserID: user, Bearer: "tok"}, "key-"+user, "Q-1", "")
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestExpiryCannotReleaseWhileAnotherReplicaConfirms(t *testing.T) {
	ctx, pool, user := raceSetup(t)
	stock, payments := &shelfStock{}, &fakePayments{}
	a := replica(pool, user, stock, payments, atTestTime)
	b := replica(pool, user, stock, payments, func() time.Time { return now.Add(ReservationTTL + time.Second) })
	o := placeRace(t, ctx, a, user)
	stock.onCommit = func() { b.expire(ctx, o.OrderID) }
	if _, err := a.ApplyPayment(ctx, o.OrderID, report(o, "CAPTURED", 660000)); err != nil {
		t.Fatal(err)
	}
	got, _ := a.Orders.Get(ctx, o.OrderID)
	if got.Status != "CONFIRMED" || stock.get(o.OrderID) != "COMMITTED" || len(payments.closes) != 0 {
		t.Fatalf("status=%s stock=%s closes=%v", got.Status, stock.get(o.OrderID), payments.closes)
	}
}

func TestPaymentDuringAnotherReplicasExpiryIsRefunded(t *testing.T) {
	ctx, pool, user := raceSetup(t)
	stock, payments := &shelfStock{}, &fakePayments{}
	a := replica(pool, user, stock, payments, atTestTime)
	b := replica(pool, user, stock, payments, func() time.Time { return now.Add(ReservationTTL + time.Second) })
	o := placeRace(t, ctx, a, user)
	entered := false
	stock.releaseFn = func() error {
		if entered {
			return nil
		}
		entered = true
		if _, err := a.ApplyPayment(ctx, o.OrderID, report(o, "CAPTURED", 660000)); err != nil && !errors.Is(err, orders.ErrStaleState) {
			t.Errorf("nested capture: %v", err)
		}
		return nil
	}
	b.expire(ctx, o.OrderID)
	if _, err := a.ApplyPayment(ctx, o.OrderID, report(o, "CAPTURED", 660000)); err != nil {
		t.Fatal(err)
	}
	got, _ := a.Orders.Get(ctx, o.OrderID)
	if got.Status != "FAILED_CLOSED" || stock.get(o.OrderID) != "RELEASED" || stock.everCommitted || got.PaymentStatus != PayRefundPending || got.RefundPendingVND != 660000 {
		t.Fatalf("order=%+v stock=%s committed=%v", got, stock.get(o.OrderID), stock.everCommitted)
	}
}

func TestCaptureDuringUnpaidCancellationIsRefunded(t *testing.T) {
	ctx, pool, user := raceSetup(t)
	stock, base := &shelfStock{}, &fakePayments{}
	payments := &gatedPayments{fakePayments: base}
	a := replica(pool, user, stock, payments, atTestTime)
	b := replica(pool, user, stock, payments, atTestTime)
	o := placeRace(t, ctx, a, user)
	entered := false
	payments.onClose = func() {
		if entered {
			return
		}
		entered = true
		if _, err := b.ApplyPayment(ctx, o.OrderID, report(o, "CAPTURED", 660000)); err != nil && !errors.Is(err, orders.ErrStaleState) {
			t.Errorf("nested capture: %v", err)
		}
	}
	if _, err := a.Cancel(ctx, user, o.OrderID); err != nil {
		t.Fatal(err)
	}
	got, _ := a.Orders.Get(ctx, o.OrderID)
	if got.Status != "CANCELLED" || stock.get(o.OrderID) != "RELEASED" || stock.everCommitted || got.PaymentStatus != PayRefundPending || got.RefundPendingVND != 660000 {
		t.Fatalf("order=%+v stock=%s committed=%v", got, stock.get(o.OrderID), stock.everCommitted)
	}
}

func TestCancellationDuringAnotherReplicasConfirmationLosesNoMoney(t *testing.T) {
	ctx, pool, user := raceSetup(t)
	stock, payments := &shelfStock{}, &fakePayments{}
	a := replica(pool, user, stock, payments, atTestTime)
	b := replica(pool, user, stock, payments, atTestTime)
	o := placeRace(t, ctx, a, user)
	entered := false
	stock.onCommit = func() {
		if entered {
			return
		}
		entered = true
		if _, err := b.Cancel(ctx, user, o.OrderID); err != nil && !errors.Is(err, orders.ErrStaleState) {
			t.Errorf("nested cancel: %v", err)
		}
	}
	if _, err := a.ApplyPayment(ctx, o.OrderID, report(o, "CAPTURED", 660000)); err != nil {
		t.Fatal(err)
	}
	got, _ := a.Orders.Get(ctx, o.OrderID)
	confirmed := got.Status == "CONFIRMED" && stock.get(o.OrderID) == "COMMITTED"
	refunded := got.Status == "CANCELLED" && stock.get(o.OrderID) == "RELEASED" && got.RefundPendingVND == 660000
	if !confirmed && !refunded {
		t.Fatalf("order=%+v stock=%s", got, stock.get(o.OrderID))
	}
}

func TestFailedCODPlacementQueuesNoConfirmationAndFreesTheVoucher(t *testing.T) {
	ctx, pool, user := raceSetup(t)
	code := "COD-" + user[len(user)-12:]
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM orders.voucher_usages WHERE voucher_code = $1`, code)
		_, _ = pool.Exec(bg, `DELETE FROM orders.voucher_campaigns WHERE voucher_code = $1`, code)
	})
	vouchers := voucher.NewPostgresStore(pool)
	if _, err := voucher.NewAdmin(vouchers).Create(ctx, code, "it", voucher.Fields{Name: "cod", DiscountPct: 10, TotalQuota: 1, PerCustomerLimit: 1, Status: voucher.StatusActive}); err != nil {
		t.Fatal(err)
	}
	stock, payments := &shelfStock{}, &fakePayments{failure: dependency.Wrap(errors.New("payment down"))}
	s := replica(pool, user, stock, payments, atTestTime)
	s.Quotes.(*fakeQuotes).quote.VoucherCode = code
	o, _, err := s.Place(ctx, Principal{UserID: user, Bearer: "tok"}, "key-"+user, "Q-1", PaymentMethodCOD)
	if err != nil || o.Status != "FAILED_CLOSED" {
		t.Fatalf("place = %+v %v", o, err)
	}
	var confirmed int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM orders.outbox_events WHERE aggregate_id = $1 AND event_type = 'order.confirmed.v1'`, o.OrderID).Scan(&confirmed); err != nil {
		t.Fatal(err)
	}
	c, _ := vouchers.Get(ctx, code)
	if confirmed != 0 || c.ReservedQuota != 0 || c.ConsumedQuota != 0 || stock.get(o.OrderID) != "RELEASED" {
		t.Fatalf("confirmed events=%d voucher reserved=%d consumed=%d stock=%s", confirmed, c.ReservedQuota, c.ConsumedQuota, stock.get(o.OrderID))
	}
}

func TestSweeperConsumesAPromotionUseLeftReserved(t *testing.T) {
	ctx, pool, user := raceSetup(t)
	campaign := "CAMP-IT-" + user[len(user)-12:]
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM orders.promotion_usages WHERE campaign_id = $1`, campaign)
		_, _ = pool.Exec(bg, `DELETE FROM orders.promotion_campaigns WHERE campaign_id = $1`, campaign)
	})
	promos := promotion.NewPostgresStore(pool)
	if _, err := promos.Create(ctx, campaign, "it", promotion.Fields{Code: campaign, Name: "it", DiscountType: promotion.TypeFixedAmount,
		DiscountValue: 1000, TotalQuota: 5, BudgetVND: 100000, PerCustomerLimit: 5, CustomerSegment: promotion.SegmentAll, Status: promotion.StatusActive}); err != nil {
		t.Fatal(err)
	}
	stock, payments := &shelfStock{}, &fakePayments{}
	a := replica(pool, user, stock, payments, atTestTime)
	o := placeRace(t, ctx, a, user)
	if _, err := a.ApplyPayment(ctx, o.OrderID, report(o, "CAPTURED", 660000)); err != nil {
		t.Fatal(err)
	}
	if err := promos.Reserve(ctx, campaign, user, o.OrderID, 1000, time.Now()); err != nil {
		t.Fatal(err)
	}
	sweeper := replica(pool, user, stock, payments, func() time.Time { return time.Now().Add(2 * time.Minute) })
	sweeper.Promotions = promos
	sweeper.Sweep(ctx)
	var state string
	if err := pool.QueryRow(ctx, `SELECT state FROM orders.promotion_usages WHERE campaign_id = $1 AND order_id = $2`, campaign, o.OrderID).Scan(&state); err != nil || state != "CONSUMED" {
		t.Fatalf("usage = %s %v, want CONSUMED", state, err)
	}
}

func TestCounterSaleSweptDuringHandoverEndsOneWay(t *testing.T) {
	for _, point := range []string{"before", "after"} {
		t.Run(point+" the goods leave", func(t *testing.T) {
			ctx, pool, user := raceSetup(t)
			stock, payments := &shelfStock{}, &fakePayments{}
			a := replica(pool, user, stock, payments, time.Now)
			b := replica(pool, user, stock, payments, func() time.Time { return time.Now().Add(PendingGrace + time.Minute) })
			sweep := func() { b.Sweep(ctx) }
			if point == "before" {
				stock.onHandover = sweep
			} else {
				stock.afterHandover = sweep
			}
			_, _, err := a.CreatePOSSale(ctx, POSSaleInput{CashierID: user, IdempotencyKey: "pos-" + user, WarehouseID: "WH-HCM-01",
				PaymentMethod: PaymentMethodPOSCash, Items: []POSItemInput{{SkuID: "SKU-A", Quantity: 1}}})
			list, _, _ := a.Orders.Query(ctx, orders.Filter{UserID: user})
			if len(list) != 1 {
				t.Fatalf("orders = %+v", list)
			}
			var events int
			if qErr := pool.QueryRow(ctx, `SELECT COUNT(*) FROM orders.outbox_events WHERE aggregate_id = $1`, list[0].OrderID).Scan(&events); qErr != nil {
				t.Fatal(qErr)
			}
			sold := list[0].Status == orders.StatusDeliveryComplete && stock.get(list[0].OrderID) == "HANDED_OVER" && events == 1 && err == nil
			returned := list[0].Status == "FAILED_CLOSED" && stock.get(list[0].OrderID) == "RELEASED" && events == 0 && err != nil
			if point == "before" && !returned || point == "after" && !sold {
				t.Fatalf("order=%s stock=%s events=%d err=%v", list[0].Status, stock.get(list[0].OrderID), events, err)
			}
		})
	}
}

func TestRefundTotalsOnlyMoveForwardAcrossReplicas(t *testing.T) {
	ctx, pool, user := raceSetup(t)
	stock, payments := &shelfStock{}, &fakePayments{}
	a := replica(pool, user, stock, payments, atTestTime)
	b := replica(pool, user, stock, payments, atTestTime)
	o := placeRace(t, ctx, a, user)
	if _, err := a.ApplyPayment(ctx, o.OrderID, report(o, "CAPTURED", 660000)); err != nil {
		t.Fatal(err)
	}
	reports := []RefundReport{{RefundedVND: 200000, PendingVND: 460000, CapturedVND: 660000}, {RefundedVND: 660000, CapturedVND: 660000}}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := []*Service{a, b}[i%2].ApplyRefund(ctx, o.OrderID, reports[(i/2)%2]); err != nil {
				t.Errorf("refund: %v", err)
			}
		}()
	}
	wg.Wait()
	got, _ := a.Orders.Get(ctx, o.OrderID)
	if got.PaymentStatus != PayRefunded || got.RefundedVND != 660000 || got.RefundPendingVND != 0 {
		t.Fatalf("order = %+v", got)
	}
}
