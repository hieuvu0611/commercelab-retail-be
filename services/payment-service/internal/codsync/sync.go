// Package codsync consumes shipment COD events (payment.cod_collected.v1 / payment.cod_cancelled.v1)
// and synchronizes payment attempts and order payment status idempotently (BE-T12).
package codsync

import (
	"context"
	"errors"
	"fmt"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/eventconsumer"
	"github.com/hieuvu0611/commercelab-retail-be/services/payment-service/internal/attempt"
)

// OrderNotifier reports attempt outcomes to order-checkout-service.
type OrderNotifier interface {
	PaymentOutcome(ctx context.Context, a attempt.Attempt) error
}

// Handler consumes fulfillment COD events.
type Handler struct {
	Store  attempt.Store
	Orders OrderNotifier
}

func (h *Handler) Handle(ctx context.Context, e events.DomainEvent) error {
	switch e.EventType {
	case events.EventPaymentCODCollected:
		return h.applyCOD(ctx, e, attempt.OutcomeCODCollected)
	case events.EventPaymentCODCancelled:
		if cancelOrder, hasFlag := e.Payload["cancelOrderPayment"].(bool); hasFlag && !cancelOrder && e.Payload["totalParcels"] == nil {
			return nil // Partial-parcel failure on multi-parcel order; remaining parcel cash still pending
		}
		return h.applyCOD(ctx, e, attempt.OutcomeCODCancelled)
	default:
		return nil
	}
}

func (h *Handler) applyCOD(ctx context.Context, e events.DomainEvent, outcome attempt.Outcome) error {
	orderID, _ := e.Payload["orderId"].(string)
	if orderID == "" {
		return eventconsumer.Permanent(fmt.Errorf("%s has no orderId", e.EventType))
	}
	cur, err := h.Store.GetByOrder(ctx, orderID)
	if errors.Is(err, attempt.ErrNotFound) {
		return eventconsumer.Permanent(fmt.Errorf("%s names unknown order %s: %w", e.EventType, orderID, err))
	}
	if err != nil {
		return fmt.Errorf("look up the attempt of order %s: %w", orderID, err)
	}

	var updated attempt.Attempt
	shipmentID, _ := e.Payload["shipmentId"].(string)
	count := numberFromEvent(e.Payload["totalParcels"])
	amount := numberFromEvent(e.Payload["amountVnd"])
	if count != 0 {
		updated, _, err = h.Store.ApplyCODParcel(ctx, cur.AttemptID, attempt.CODParcel{
			ShipmentID: shipmentID, TotalParcels: int(count), Collected: outcome == attempt.OutcomeCODCollected, AmountVND: amount,
		})
	} else {
		// Legacy events have no parcel count. Keep their existing event-id replay behavior.
		if outcome == attempt.OutcomeCODCollected && amount <= 0 {
			amount = cur.AmountVND
		}
		updated, _, err = h.Store.Apply(ctx, cur.AttemptID, outcome, amount, e.EventID)
	}
	if err != nil {
		return fmt.Errorf("apply %s to attempt %s: %w", outcome, cur.AttemptID, err)
	}

	if h.Orders != nil {
		if err := h.Orders.PaymentOutcome(ctx, updated); err != nil {
			return fmt.Errorf("notify order %s after COD %s: %w", orderID, outcome, err)
		}
	}
	return nil
}

func numberFromEvent(value any) int64 {
	switch n := value.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	default:
		return 0
	}
}
