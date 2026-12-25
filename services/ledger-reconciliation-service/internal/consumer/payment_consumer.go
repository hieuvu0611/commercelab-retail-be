package consumer

import (
	"context"
	"fmt"
	"log"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/eventconsumer"
	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/internal/domain"
	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/internal/repository"
)

type PaymentHandler struct {
	Repo *repository.LedgerRepository
}

func (h *PaymentHandler) Handle(ctx context.Context, e events.DomainEvent) error {
	var kind domain.MovementKind
	switch e.EventType {
	case events.EventPaymentCaptured:
		kind = domain.KindCollection
	case events.EventPaymentRefunded:
		kind = domain.KindRefund
	default:
		return nil
	}
	method := stringField(e.Payload, "paymentMethod")
	if method == "" {
		log.Printf("[ledger] skipping %s without paymentMethod; its replayed copy is posted instead", e.EventID)
		return nil
	}
	amount, _ := int64Field(e.Payload, "amountVnd")
	movement, entry, err := domain.PostMoneyEvent(domain.MoneyEvent{
		EventID: e.EventID, Kind: kind, Method: method, OrderID: stringField(e.Payload, "orderId"),
		AmountVND: amount, OccurredAt: e.OccurredAt,
	}, "payment-consumer")
	if err != nil {
		return eventconsumer.Permanent(fmt.Errorf("invalid money event: %w", err))
	}
	if err := h.Repo.RecordMovement(ctx, movement, entry); err != nil {
		return fmt.Errorf("record money event %s: %w", e.EventID, err)
	}
	return nil
}
