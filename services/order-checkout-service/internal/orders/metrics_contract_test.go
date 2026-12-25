package orders

import (
	"context"
	"testing"
	"time"
)

func runMetricsContract(t *testing.T, newStore func(t *testing.T) Store, uniq func(string) string, createdAt func(t *testing.T, s Store, orderID string, at time.Time)) {
	ctx := context.Background()

	t.Run("counts every order and the ones that were ever confirmed", func(t *testing.T) {
		s := newStore(t)
		start := time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC)
		place := func(path ...string) {
			user := uniq("u")
			o, _, err := s.Create(ctx, uniq("k"), HashIntent(user, "Q-1"), sampleOrder(uniq("O"), user, "Q-1"))
			if err != nil {
				t.Fatal(err)
			}
			createdAt(t, s, o.OrderID, start.Add(time.Hour))
			from := StatusPending
			for _, to := range path {
				if _, err := s.Transition(ctx, o.OrderID, from, to, PaymentUnpaid, ""); err != nil {
					t.Fatal(err)
				}
				from = to
			}
		}
		place()
		place("CANCELLED")
		place("CONFIRMED")
		place("CONFIRMED", "CANCELLED")
		place("CONFIRMED", "CANCEL_REQUESTED")
		place("CONFIRMED", "IN_FULFILLMENT", "DELIVERED")
		place(StatusDeliveryComplete)

		after, err := s.Metrics(ctx, &start)
		if err != nil {
			t.Fatal(err)
		}
		if after.TotalOrders != 7 || after.ConfirmedOrders != 5 {
			t.Fatalf("metrics = %+v, want 7 orders and 5 confirmed", after)
		}
		future := start.Add(24 * time.Hour)
		if got, err := s.Metrics(ctx, &future); err != nil || got.TotalOrders != 0 || got.ConfirmedOrders != 0 {
			t.Fatalf("future period = %+v, %v", got, err)
		}
		if all, err := s.Metrics(ctx, nil); err != nil || all.TotalOrders < after.TotalOrders {
			t.Fatalf("all time = %+v, %v", all, err)
		}
	})
}
