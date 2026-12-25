package consumer

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/eventconsumer"
	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/internal/domain"
	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/internal/repository"
)

type POSHandler struct {
	Repo *repository.LedgerRepository
}

func (h *POSHandler) Handle(ctx context.Context, e events.DomainEvent) error {
	if e.EventType != events.EventPOSSaleCompleted {
		return nil
	}
	if h == nil || h.Repo == nil {
		return nil
	}
	orderID := stringField(e.Payload, "orderId")
	if orderID == "" {
		orderID = strings.TrimSpace(e.AggregateID)
	}
	paymentMethod := strings.ToUpper(stringField(e.Payload, "paymentMethod"))
	warehouseID := stringField(e.Payload, "warehouseId")
	cashierID := stringField(e.Payload, "cashierId")
	totalVND, ok := int64Field(e.Payload, "totalVnd")
	if orderID == "" || !ok || totalVND <= 0 {
		return eventconsumer.Permanent(fmt.Errorf("invalid pos.sale.completed: orderId=%q totalVnd=%d", orderID, totalVND))
	}

	entryID := "JE-POS-" + orderID
	entry, err := domain.NewPOSSaleCompletedEntry(entryID, orderID, warehouseID, paymentMethod, totalVND, cashierID)
	if err != nil {
		return eventconsumer.Permanent(fmt.Errorf("unsupported pos.sale.completed: %w", err))
	}
	if err := h.record(ctx, e, paymentMethod, orderID, totalVND, entry); err != nil {
		return fmt.Errorf("record POS ledger entry for %s: %w", orderID, err)
	}
	return nil
}

func (h *POSHandler) record(ctx context.Context, e events.DomainEvent, paymentMethod, orderID string, totalVND int64, entry domain.JournalEntry) error {
	channel := domain.ChannelGateway
	if paymentMethod == domain.MethodPOSCash {
		channel = domain.ChannelTill
	}
	return h.Repo.RecordMovement(ctx, domain.Movement{
		MovementID: entry.EntryID, Kind: domain.KindCollection, Channel: channel, OrderID: orderID,
		AmountVND: totalVND, OccurredAt: e.OccurredAt, EntryID: entry.EntryID,
	}, entry)
}

func stringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func int64Field(m map[string]any, key string) (int64, bool) {
	if m == nil {
		return 0, false
	}
	v, ok := m[key]
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case float64:
		return int64(n), true
	case json.Number:
		parsed, err := n.Int64()
		return parsed, err == nil
	default:
		return 0, false
	}
}
