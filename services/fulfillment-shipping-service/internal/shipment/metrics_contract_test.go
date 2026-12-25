package shipment

import (
	"context"
	"testing"
	"time"
)

func runDeliveryMetricsContract(t *testing.T, store Store, uniq func(string) string) {
	ctx := context.Background()

	t.Run("counts parcels delivered by their due date against all parcels due in the period", func(t *testing.T) {
		asOf := time.Now().UTC().Truncate(time.Second)
		day := 24 * time.Hour
		since := asOf.Add(-7 * day)
		countAt := func(from *time.Time) (int, int) {
			got, err := store.DeliveryMetrics(ctx, from, asOf)
			if err != nil {
				t.Fatal(err)
			}
			return got.DueCount, got.OnTimeCount
		}
		dueBefore, onTimeBefore := countAt(&since)
		allDueBefore, allOnTimeBefore := countAt(nil)

		add := func(status Status, due time.Duration, delivered *time.Duration) {
			s, err := New(uniq("O"), "u", "WH-HCM-01", []Item{{SkuID: "A", Quantity: 1}}, now)
			if err != nil {
				t.Fatal(err)
			}
			s.DueAt = asOf.Add(due)
			if _, _, err := store.Create(ctx, s, uniq("evt"), createdEvent(s)); err != nil {
				t.Fatal(err)
			}
			next := s
			next.Status = status
			next.Version = s.Version + 1
			if delivered != nil {
				at := asOf.Add(*delivered)
				next.DeliveredAt = &at
			}
			if err := store.Save(ctx, next, s.Version); err != nil {
				t.Fatal(err)
			}
		}
		early, late := -3*day, -day
		add(StatusDelivered, -2*day, &early)
		add(StatusDelivered, -2*day, &late)
		add(StatusInTransit, -day, nil)
		add(StatusDelivered, day, &late)
		add(StatusStoppedForCancel, -day, nil)
		add(StatusInTransit, -60*day, nil)

		due, onTime := countAt(&since)
		if due-dueBefore != 3 || onTime-onTimeBefore != 1 {
			t.Fatalf("7 days: due = %d on time = %d, want 3 and 1", due-dueBefore, onTime-onTimeBefore)
		}
		allDue, allOnTime := countAt(nil)
		if allDue-allDueBefore != 4 || allOnTime-allOnTimeBefore != 1 {
			t.Fatalf("all: due = %d on time = %d, want 4 and 1", allDue-allDueBefore, allOnTime-allOnTimeBefore)
		}
	})
}
