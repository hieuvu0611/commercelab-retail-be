package repository

import (
	"context"
	"maps"
	"slices"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/outbox"
	"github.com/jackc/pgx/v5"
)

const OutboxTable = "inventory.outbox_events"

const aggregateInventory = "Inventory"

const (
	caseTransferDiscrepancy = "TRANSFER_DISCREPANCY"
	caseReceivingShortage   = "RECEIVING_SHORTAGE"
	caseStocktakeShortage   = "STOCKTAKE_SHORTAGE"
)

func (r *InventoryRepository) caseEvent(caseID, caseType, referenceID, warehouseID, reason string, extra map[string]any) events.DomainEvent {
	payload := map[string]any{"caseId": caseID, "caseType": caseType, "referenceId": referenceID, "warehouseId": warehouseID, "reason": reason}
	maps.Copy(payload, extra)
	return outbox.NewEvent(events.EventExceptionCaseOpened, aggregateInventory, referenceID, r.now(), payload)
}

func (r *InventoryRepository) recordEvent(ctx context.Context, tx pgx.Tx, e events.DomainEvent) error {
	if tx == nil {
		r.events = append(r.events, e)
		return nil
	}
	return dependency.Wrap(outbox.Insert(ctx, tx, OutboxTable, e))
}

func (r *InventoryRepository) PendingEvents() []events.DomainEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}
