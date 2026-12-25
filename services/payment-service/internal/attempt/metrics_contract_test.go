package attempt

import (
	"context"
	"testing"
	"time"
)

func runMetricsContract(t *testing.T, store Store, uniq func(string) string) {
	t.Helper()
	ctx := context.Background()
	metrics := store.(MetricsStore)
	reservations := store.(ReservationStore)
	read := func(since *time.Time) Totals {
		got, err := metrics.Metrics(ctx, since)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	paid := func() Attempt {
		order := uniq("O")
		a := Attempt{AttemptID: "PAY-" + order, OrderID: order, UserID: uniq("u"), IdempotencyKey: "pay-" + order, AmountVND: 660000}
		if _, _, err := store.Create(ctx, a); err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.Apply(ctx, a.AttemptID, OutcomeCaptured, 660000, ""); err != nil {
			t.Fatal(err)
		}
		return a
	}

	t.Run("reports money still owed once per order whether owed by obligation or reservation", func(t *testing.T) {
		start := time.Now().Add(-time.Minute)
		future := time.Now().Add(time.Hour)
		before := read(&start)

		a, b := paid(), paid()
		reservation := uniq("res")
		if _, err := reservations.ReserveRefund(ctx, a.OrderID, reservation, 100000); err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.CloseFor(ctx, a.AttemptID, ReasonOrderCancelled, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := reservations.ReserveRefund(ctx, b.OrderID, uniq("res"), 50000); err != nil {
			t.Fatal(err)
		}

		owed := read(&start)
		if owed.PendingRefundsVND-before.PendingRefundsVND != 710000 || owed.PendingRefundOrderCount-before.PendingRefundOrderCount != 2 {
			t.Fatalf("owed = %+v before = %+v", owed, before)
		}
		if later := read(&future); later.PendingRefundsVND != owed.PendingRefundsVND || later.TotalRefundedVND != 0 || later.GrossCollectedVND != 0 {
			t.Fatalf("future period = %+v", later)
		}

		if _, err := reservations.CompleteRefundReservation(ctx, a.OrderID, reservation, 100000, "SIM-RF-1", "RETURN"); err != nil {
			t.Fatal(err)
		}
		paidOut := read(&start)
		if owed.PendingRefundsVND-paidOut.PendingRefundsVND != 100000 || paidOut.TotalRefundedVND-before.TotalRefundedVND != 100000 {
			t.Fatalf("after payout = %+v", paidOut)
		}
		if later := read(&future); later.TotalRefundedVND != 0 {
			t.Fatalf("payout counted in a future period: %+v", later)
		}
	})
}
