package possync

import (
	"context"
	"errors"
	"fmt"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/eventconsumer"
	"github.com/hieuvu0611/commercelab-retail-be/services/payment-service/internal/attempt"
)

type Handler struct {
	Store attempt.Store
}

func (h *Handler) Handle(ctx context.Context, e events.DomainEvent) error {
	if e.EventType != events.EventPOSSaleCompleted {
		return nil
	}
	orderID, _ := e.Payload["orderId"].(string)
	cashierID, _ := e.Payload["cashierId"].(string)
	method, _ := e.Payload["paymentMethod"].(string)
	amount, _ := e.Payload["totalVnd"].(float64)
	_, err := h.Store.RecordCounterSale(ctx, attempt.CounterSale{
		OrderID: orderID, CashierID: cashierID, PaymentMethod: method, AmountVND: int64(amount), SoldAt: e.OccurredAt,
	})
	if errors.Is(err, attempt.ErrInvalidOutcome) {
		return eventconsumer.Permanent(fmt.Errorf("invalid %s of order %q: %w", e.EventType, orderID, err))
	}
	return err
}
