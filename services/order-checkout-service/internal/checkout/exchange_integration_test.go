//go:build integration

package checkout

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/db"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/orders"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/saga"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/snapshot"
)

func TestExchangeAndStaffCancelOnPostgres(t *testing.T) {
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

	run := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000_000)
	user := "it-exc-" + run
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM orders.idempotency_keys WHERE user_id = $1`, user)
		_, _ = pool.Exec(bg, `DELETE FROM orders.orders WHERE user_id = $1`, user)
	})

	store, snaps := orders.NewPostgresStore(pool), snapshot.NewMemoryStore()
	original := orders.Order{OrderID: "O-EXC-" + run, UserID: user, AddressID: "addr-1", WarehouseID: "WH-HCM-01",
		SubtotalVND: 300000, TotalPayableVND: 300000,
		Items: []orders.Item{{SkuID: "SKU-BALO-BLACK-20L", SkuName: "Backpack", Quantity: 1, UnitPriceVND: 300000, AllocatedUnitPaidVND: 300000}}}
	if _, _, err := store.Create(ctx, "key-"+run, "hash", original); err != nil {
		t.Fatal(err)
	}
	if err := snaps.Save(ctx, snapshot.Snapshot{OrderID: original.OrderID, UserID: user}); err != nil {
		t.Fatal(err)
	}
	svc := New(Deps{Orders: store, Stock: &fakeStock{}, Payments: &fakePayments{}, Snapshots: snaps,
		Catalog: priceList{"SKU-BALO-RED-20L": 300000}, Fulfillment: &fakeFulfillment{result: StopStopped}})

	in := ExchangeInput{ReturnID: "RET-" + run, OriginalOrderID: original.OrderID, WarehouseID: "WH-HCM-01", Attempt: 1,
		Items: []ExchangeItem{{SkuID: "SKU-BALO-RED-20L", ReplacesSkuID: "SKU-BALO-BLACK-20L", Quantity: 1}}}
	first, err := svc.CreateExchange(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	again, err := svc.CreateExchange(ctx, in)
	if err != nil || again.OrderID != first.OrderID || again.Status != string(saga.StateConfirmed) || again.TotalPayableVND != 0 || again.PaymentMethod != PaymentMethodExchange {
		t.Fatalf("stored = %+v %v", again, err)
	}
	if _, err := svc.CancelByStaff(ctx, first.OrderID, StaffCancellation{ActorID: "staff-1", ReasonCode: "SELLER_FAULT"}); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, first.OrderID)
	if err != nil || got.Status != string(saga.StateCancelled) || got.CancelledBy != "staff-1" || got.CancelReason != "SELLER_FAULT" || got.RefundPendingVND != 0 {
		t.Fatalf("cancelled = %+v %v", got, err)
	}
}
