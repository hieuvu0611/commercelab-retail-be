package refundwatch

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/casefeed"
)

const categoryRefundStuck = "REFUND_STUCK"

type Cases interface {
	Post(ctx context.Context, c casefeed.Case) error
}

type Watch struct {
	store Store
	cases Cases
	limit time.Duration
	now   func() time.Time
}

func New(store Store, cases Cases, limit time.Duration, now func() time.Time) *Watch {
	return &Watch{store: store, cases: cases, limit: limit, now: now}
}

func (w *Watch) Handle(ctx context.Context, e events.DomainEvent) error {
	orderID, _ := e.Payload["orderId"].(string)
	if orderID == "" {
		return nil
	}
	switch e.EventType {
	case events.EventPaymentLateRefundNeed:
		return w.store.Due(ctx, orderID, e.OccurredAt.Add(w.limit))
	case events.EventOrderCancelled:
		if refund, _ := e.Payload["refundAmountVnd"].(float64); refund > 0 {
			return w.store.Due(ctx, orderID, e.OccurredAt.Add(w.limit))
		}
	case events.EventPaymentRefunded:
		if pending, ok := e.Payload["refundPendingVnd"].(float64); ok && pending == 0 {
			return w.store.Settle(ctx, orderID, w.now())
		}
	}
	return nil
}

func (w *Watch) RunOnce(ctx context.Context) error {
	overdue, err := w.store.Overdue(ctx, w.now())
	if err != nil {
		return err
	}
	for _, orderID := range overdue {
		c := casefeed.Case{
			CaseID: "CASE-REFUND-" + orderID, Category: categoryRefundStuck, ReferenceID: orderID,
			Summary: fmt.Sprintf("The refund of order %s is still unpaid after %s", orderID, w.limit),
		}
		if err := w.cases.Post(ctx, c); err != nil {
			return err
		}
		if err := w.store.Settle(ctx, orderID, w.now()); err != nil {
			return err
		}
	}
	return nil
}

func (w *Watch) Run(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := w.RunOnce(ctx); err != nil {
				log.Printf("[notification-service] stuck refund check failed: %v", err)
			}
		}
	}
}
