package checkout

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/orders"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/saga"
)

type priceList map[string]int64

func (p priceList) GetSKUPrice(_ context.Context, skuID string) (SKUPricing, error) {
	price, ok := p[skuID]
	if !ok {
		return SKUPricing{}, ErrInvalidSKU
	}
	return SKUPricing{SkuID: skuID, Name: skuID, UnitPriceVND: price}, nil
}

func exchangeFixture(t *testing.T) (*fixture, orders.Order) {
	t.Helper()
	f := newFixture()
	f.svc.Catalog = priceList{"SKU-BALO-RED-20L": 300000, "SKU-DEARER": 310000}
	return f, f.paid(t)
}

func exchangeOf(original orders.Order, replacement string, attempt int) ExchangeInput {
	return ExchangeInput{ReturnID: "RET-1", OriginalOrderID: original.OrderID, WarehouseID: "WH-HCM-01", Attempt: attempt,
		Items: []ExchangeItem{{SkuID: replacement, ReplacesSkuID: "SKU-BALO-BLACK-20L", Quantity: 1}}}
}

func TestAnExchangeCreatesOneConfirmedOrderWithNothingToPay(t *testing.T) {
	f, original := exchangeFixture(t)
	confirmedBefore := countEvents(f, events.EventOrderConfirmed)
	first, err := f.svc.CreateExchange(context.Background(), exchangeOf(original, "SKU-BALO-RED-20L", 1))
	if err != nil || first.Status != string(saga.StateConfirmed) || first.TotalPayableVND != 0 || first.UserID != original.UserID ||
		first.PaymentMethod != PaymentMethodExchange || first.SubtotalVND != 300000 || first.Items[0].LineDiscountVND != 300000 {
		t.Fatalf("exchange = %+v %v", first, err)
	}
	again, err := f.svc.CreateExchange(context.Background(), exchangeOf(original, "SKU-BALO-RED-20L", 1))
	if err != nil || again.OrderID != first.OrderID {
		t.Fatalf("replay = %+v %v", again, err)
	}
	if n := countEvents(f, events.EventOrderConfirmed) - confirmedBefore; n != 1 {
		t.Fatalf("confirmed events = %d", n)
	}
	if snap, found, err := f.snaps.Get(context.Background(), first.OrderID); err != nil || !found || snap.ShippingAddress.Recipient == "" {
		t.Fatalf("snapshot = %+v %v %v", snap, found, err)
	}
}

func TestAnExchangeAtAnotherPriceOrWithoutStockHoldsNothing(t *testing.T) {
	f, original := exchangeFixture(t)
	reserved := f.stock.reserves
	if _, err := f.svc.CreateExchange(context.Background(), exchangeOf(original, "SKU-DEARER", 1)); !errors.Is(err, ErrExchangePriceMismatch) {
		t.Fatalf("price = %v", err)
	}
	if f.stock.reserves != reserved {
		t.Fatal("a refused price reserved stock")
	}
	f.stock.reserveFn = func() error { return ErrOutOfStock }
	if _, err := f.svc.CreateExchange(context.Background(), exchangeOf(original, "SKU-BALO-RED-20L", 1)); !errors.Is(err, ErrOutOfStock) {
		t.Fatalf("stock = %v", err)
	}
	if _, err := f.svc.CreateExchange(context.Background(), exchangeOf(original, "SKU-BALO-RED-20L", 1)); !errors.Is(err, ErrExchangeFailed) {
		t.Fatalf("replay of a closed exchange = %v", err)
	}
	f.stock.reserveFn = nil
	if got, err := f.svc.CreateExchange(context.Background(), exchangeOf(original, "SKU-BALO-RED-20L", 2)); err != nil || got.Status != string(saga.StateConfirmed) {
		t.Fatalf("next attempt = %+v %v", got, err)
	}
}

func TestOnlyStaffCancelAnExchangeAndNothingIsOwed(t *testing.T) {
	f, original := exchangeFixture(t)
	replacement, err := f.svc.CreateExchange(context.Background(), exchangeOf(original, "SKU-BALO-RED-20L", 1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.cancel(t, replacement); !errors.Is(err, ErrNotCancellable) {
		t.Fatalf("customer cancel = %v", err)
	}
	closes := len(f.payments.closes)
	got, err := f.cancelByStaff(t, replacement, "SELLER_FAULT")
	if err != nil || got.Status != string(saga.StateCancelled) || got.PaymentStatus != saga.PayUnpaid || got.RefundPendingVND != 0 {
		t.Fatalf("staff cancel = %+v %v", got, err)
	}
	if f.stock.committedReleases != 1 || len(f.payments.closes) != closes {
		t.Fatalf("released=%d closes=%v", f.stock.committedReleases, f.payments.closes)
	}
}

func TestTwoUnitsExchangedForOneSkuBecomeOneLine(t *testing.T) {
	f, original := exchangeFixture(t)
	in := exchangeOf(original, "SKU-BALO-RED-20L", 1)
	in.Items = append(in.Items, in.Items[0])
	got, err := f.svc.CreateExchange(context.Background(), in)
	if err != nil || len(got.Items) != 1 || got.Items[0].Quantity != 2 || got.DiscountVND != 600000 || len(f.stock.lastLines) != 1 {
		t.Fatalf("exchange = %+v %v", got, err)
	}
}

func TestAnExchangeWhoseKeyAndOrderShareALockStripeStillFinishes(t *testing.T) {
	f, original := exchangeFixture(t)
	orderID := ""
	for i := 0; orderID == ""; i++ {
		candidate := "O-SHARED-" + strconv.Itoa(i)
		if lockStripe(candidate) == lockStripe("exchange-RET-1-1") {
			orderID = candidate
		}
	}
	f.svc.WithIDs(func() string { return orderID })

	finished := make(chan error, 1)
	go func() {
		_, err := f.svc.CreateExchange(context.Background(), exchangeOf(original, "SKU-BALO-RED-20L", 1))
		finished <- err
	}()

	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("exchange: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the exchange is waiting for a lock it already holds")
	}
}
