package possync

import (
	"context"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/eventconsumer"
	"github.com/hieuvu0611/commercelab-retail-be/services/payment-service/internal/attempt"
)

func saleEvent(payload map[string]any) events.DomainEvent {
	return events.DomainEvent{
		EventID: "evt-1", EventType: events.EventPOSSaleCompleted, AggregateID: "ord-pos-1",
		OccurredAt: time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC), Payload: payload,
	}
}

func TestHandleRecordsTheCounterSaleCollectionOnce(t *testing.T) {
	ctx := context.Background()
	store := attempt.NewMemoryStore()
	handler := &Handler{Store: store}
	event := saleEvent(map[string]any{"orderId": "ord-pos-1", "cashierId": "staff-1", "paymentMethod": "POS_CARD", "totalVnd": float64(450000)})

	for range 2 {
		if err := handler.Handle(ctx, event); err != nil {
			t.Fatal(err)
		}
	}

	totals, err := store.Metrics(ctx, nil)
	if err != nil || totals.GrossCollectedVND != 450000 {
		t.Fatalf("totals = %+v, %v", totals, err)
	}
	if written := store.Outbox(); len(written) != 0 {
		t.Fatalf("the ledger already posts the sale from the order event, got %+v", written)
	}
}

func TestHandleIgnoresOtherAndMalformedEvents(t *testing.T) {
	ctx := context.Background()
	store := attempt.NewMemoryStore()
	handler := &Handler{Store: store}
	other := saleEvent(map[string]any{"orderId": "ord-pos-1", "paymentMethod": "POS_CASH", "totalVnd": float64(1000)})
	other.EventType = events.EventPaymentCaptured

	if err := handler.Handle(ctx, other); err != nil {
		t.Fatal(err)
	}
	for _, event := range []events.DomainEvent{
		saleEvent(map[string]any{"orderId": "ord-pos-1", "paymentMethod": "COD", "totalVnd": float64(1000)}),
		saleEvent(map[string]any{"orderId": "ord-pos-1", "paymentMethod": "POS_CASH"}),
		saleEvent(map[string]any{"paymentMethod": "POS_CASH", "totalVnd": float64(1000)}),
	} {
		if err := handler.Handle(ctx, event); !eventconsumer.IsPermanent(err) {
			t.Fatalf("err = %v, want a permanent failure", err)
		}
	}

	if _, err := store.GetByOrder(ctx, "ord-pos-1"); err != attempt.ErrNotFound {
		t.Fatalf("err = %v", err)
	}
}
