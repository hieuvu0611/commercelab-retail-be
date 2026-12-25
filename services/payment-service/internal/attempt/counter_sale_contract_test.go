package attempt

import (
	"context"
	"errors"
	"testing"
	"time"
)

func runCounterSaleContract(t *testing.T, store Store, uniq func(string) string) {
	t.Helper()
	ctx := context.Background()
	metrics := store.(MetricsStore)
	soldAt := time.Date(2001, 3, 4, 5, 6, 7, 0, time.UTC)
	read := func(since time.Time) int64 {
		got, err := metrics.Metrics(ctx, &since)
		if err != nil {
			t.Fatal(err)
		}
		return got.GrossCollectedVND
	}

	t.Run("a counter sale is collected once, dated when it was sold", func(t *testing.T) {
		sale := CounterSale{OrderID: uniq("ord-pos"), CashierID: uniq("cashier"), PaymentMethod: "POS_CASH", AmountVND: 300000, SoldAt: soldAt}
		before, beforeLater := read(soldAt), read(soldAt.Add(time.Second))

		for i := range 2 {
			recorded, err := store.RecordCounterSale(ctx, sale)
			if err != nil || recorded != (i == 0) {
				t.Fatalf("delivery %d: recorded=%v err=%v", i+1, recorded, err)
			}
		}

		got, err := store.GetByOrder(ctx, sale.OrderID)
		if err != nil || got.Status != StatusCOLLECTED || got.PaymentMethod != "POS_CASH" || got.UserID != sale.CashierID ||
			got.AmountVND != 300000 || got.CapturedAmountVND != 300000 || got.OutcomeAt == nil || !got.OutcomeAt.Equal(soldAt) {
			t.Fatalf("attempt = %+v, %v", got, err)
		}
		sum, err := store.Summary(ctx, sale.OrderID)
		if err != nil || sum.ExpectedVND != 300000 || sum.CapturedVND != 300000 || sum.RefundedVND != 0 || sum.RefundPending != 0 {
			t.Fatalf("summary = %+v, %v", sum, err)
		}
		if delta := read(soldAt) - before; delta != 300000 {
			t.Fatalf("collected since the sale grew by %d", delta)
		}
		if delta := read(soldAt.Add(time.Second)) - beforeLater; delta != 0 {
			t.Fatalf("a period after the sale grew by %d", delta)
		}
	})

	t.Run("a counter sale needs a counter payment method and a positive amount", func(t *testing.T) {
		valid := CounterSale{OrderID: uniq("ord-pos"), CashierID: "c", PaymentMethod: "POS_CARD", AmountVND: 1000, SoldAt: soldAt}
		for name, broken := range map[string]func(*CounterSale){
			"method":  func(s *CounterSale) { s.PaymentMethod = "COD" },
			"amount":  func(s *CounterSale) { s.AmountVND = 0 },
			"order":   func(s *CounterSale) { s.OrderID = "" },
			"sold at": func(s *CounterSale) { s.SoldAt = time.Time{} },
		} {
			sale := valid
			broken(&sale)
			if _, err := store.RecordCounterSale(ctx, sale); !errors.Is(err, ErrInvalidOutcome) {
				t.Fatalf("%s: err = %v", name, err)
			}
		}
	})

	t.Run("a counter sale refund names the counter payment method", func(t *testing.T) {
		sale := CounterSale{OrderID: uniq("ord-pos"), CashierID: "c", PaymentMethod: MethodPOSCash, AmountVND: 90000, SoldAt: soldAt}
		if _, err := store.RecordCounterSale(ctx, sale); err != nil {
			t.Fatal(err)
		}
		got, err := store.GetByOrder(ctx, sale.OrderID)
		if err != nil || got.Method() != MethodPOSCash {
			t.Fatalf("method = %q, %v", got.Method(), err)
		}
	})
}
