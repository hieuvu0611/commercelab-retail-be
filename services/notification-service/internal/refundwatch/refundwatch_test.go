package refundwatch

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/casefeed"
)

type recorder struct {
	posted []casefeed.Case
	err    error
}

func (r *recorder) Post(_ context.Context, c casefeed.Case) error {
	if r.err != nil {
		return r.err
	}
	r.posted = append(r.posted, c)
	return nil
}

func event(eventType, orderID string, at time.Time, payload map[string]any) events.DomainEvent {
	payload["orderId"] = orderID
	return events.DomainEvent{EventID: "evt", EventType: eventType, OccurredAt: at, Payload: payload}
}

func TestOwedRefundsOpenOneCaseAfterTheLimitUnlessPaid(t *testing.T) {
	storeContract(t, NewMemoryStore(), "")
}

func storeContract(t *testing.T, store Store, prefix string) {
	t.Helper()
	ctx := context.Background()
	start := time.Now().UTC()
	cases := &recorder{}
	now := start
	watch := New(store, cases, 24*time.Hour, func() time.Time { return now })
	handle := func(e events.DomainEvent) {
		t.Helper()
		if err := watch.Handle(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	run := func() []casefeed.Case {
		t.Helper()
		before := len(cases.posted)
		if err := watch.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		var mine []casefeed.Case
		for _, c := range cases.posted[before:] {
			if len(c.ReferenceID) > len(prefix) && c.ReferenceID[:len(prefix)] == prefix {
				mine = append(mine, c)
			}
		}
		return mine
	}
	cancelled, late, paid, early, unpaidCancel := prefix+"O-CANCEL", prefix+"O-LATE", prefix+"O-PAID", prefix+"O-EARLY", prefix+"O-FREE"

	handle(event(events.EventOrderCancelled, cancelled, start, map[string]any{"refundAmountVnd": float64(5)}))
	handle(event(events.EventPaymentLateRefundNeed, late, start, map[string]any{"amountVnd": float64(5)}))
	handle(event(events.EventOrderCancelled, paid, start, map[string]any{"refundAmountVnd": float64(5)}))
	handle(event(events.EventPaymentRefunded, paid, start, map[string]any{"refundPendingVnd": float64(0)}))
	handle(event(events.EventPaymentRefunded, early, start, map[string]any{"refundPendingVnd": float64(0)}))
	handle(event(events.EventOrderCancelled, early, start, map[string]any{"refundAmountVnd": float64(5)}))
	handle(event(events.EventOrderCancelled, unpaidCancel, start, map[string]any{"refundAmountVnd": float64(0)}))
	handle(event(events.EventPaymentRefunded, late, start, map[string]any{"refundPendingVnd": float64(1)}))

	if opened := run(); len(opened) != 0 {
		t.Fatalf("before the limit: %+v", opened)
	}
	now = start.Add(25 * time.Hour)
	cases.err = errors.New("backoffice is down")
	if err := watch.RunOnce(ctx); err == nil {
		t.Fatal("expected the post error")
	}
	cases.err = nil
	opened := run()
	got := map[string]casefeed.Case{}
	for _, c := range opened {
		got[c.ReferenceID] = c
	}
	if len(opened) != 2 || got[cancelled].CaseID != "CASE-REFUND-"+cancelled || got[cancelled].Category != "REFUND_STUCK" || got[late].CaseID != "CASE-REFUND-"+late {
		t.Fatalf("after the limit: %+v", opened)
	}
	if again := run(); len(again) != 0 {
		t.Fatalf("opened again: %+v", again)
	}
}
