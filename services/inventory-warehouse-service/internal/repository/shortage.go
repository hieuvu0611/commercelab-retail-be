package repository

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/domain"
	"github.com/jackc/pgx/v5"
)

const (
	pickShortageActor    = "system:picking"
	adjustmentPending    = "PENDING_APPROVAL"
	pickStocktakeIDBytes = 12
)

type shortageClaim struct {
	adjustmentID string
	missing      int64
}

func quarantinePendingShortages(ctx context.Context, tx pgx.Tx, skuID, warehouseID string) error {
	var free int64
	err := tx.QueryRow(ctx, `
		SELECT GREATEST(on_hand - unsellable - reserved - committed, 0)
		FROM inventory.stock_items WHERE sku_id = $1 AND warehouse_id = $2 FOR UPDATE
	`, skuID, warehouseID).Scan(&free)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return dependency.Wrap(err)
	}
	if free == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `
		SELECT adjustment_id, -diff_qty - quarantined_qty FROM inventory.stock_adjustments
		WHERE sku_id = $1 AND warehouse_id = $2 AND status = $3 AND diff_qty < 0 AND quarantined_qty < -diff_qty
		ORDER BY created_at, adjustment_id FOR UPDATE
	`, skuID, warehouseID, adjustmentPending)
	if err != nil {
		return dependency.Wrap(err)
	}
	claims, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (shortageClaim, error) {
		var c shortageClaim
		return c, row.Scan(&c.adjustmentID, &c.missing)
	})
	if err != nil {
		return dependency.Wrap(err)
	}
	for _, claim := range claims {
		take := min(claim.missing, free)
		if take == 0 {
			break
		}
		if _, err := tx.Exec(ctx, `
			UPDATE inventory.stock_items SET unsellable = unsellable + $1, version = version + 1, updated_at = NOW()
			WHERE sku_id = $2 AND warehouse_id = $3
		`, take, skuID, warehouseID); err != nil {
			return dependency.Wrap(err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE inventory.stock_adjustments SET quarantined_qty = quarantined_qty + $1 WHERE adjustment_id = $2
		`, take, claim.adjustmentID); err != nil {
			return dependency.Wrap(err)
		}
		free -= take
	}
	return nil
}

func (r *InventoryRepository) quarantinePendingShortagesInMemory(skuID, warehouseID string) error {
	stock, ok := r.engine.GetStock(warehouseID, skuID)
	if !ok {
		return nil
	}
	free := max(stock.Available(), 0)
	var pending []*domain.StockAdjustment
	for _, adj := range r.adjustments {
		if adj.SkuID == skuID && adj.WarehouseID == warehouseID && adj.Status == adjustmentPending && adj.QuarantinedQty < -adj.DiffQty {
			pending = append(pending, adj)
		}
	}
	sort.Slice(pending, func(i, j int) bool {
		if pending[i].CreatedAt.Equal(pending[j].CreatedAt) {
			return pending[i].AdjustmentID < pending[j].AdjustmentID
		}
		return pending[i].CreatedAt.Before(pending[j].CreatedAt)
	})
	for _, adj := range pending {
		take := min(-adj.DiffQty-adj.QuarantinedQty, free)
		if take == 0 {
			break
		}
		if err := r.engine.QuarantineDiscrepancy(warehouseID, skuID, take); err != nil {
			return err
		}
		adj.QuarantinedQty += take
		free -= take
	}
	return nil
}

func (r *InventoryRepository) feedShortagesInMemory(warehouseID string, lines []domain.ReserveLine) error {
	for _, line := range lines {
		if err := r.quarantinePendingShortagesInMemory(line.SkuID, warehouseID); err != nil {
			return err
		}
	}
	return nil
}

func (r *InventoryRepository) openShortageCase(ctx context.Context, tx pgx.Tx, adj domain.StockAdjustment) error {
	orders, err := r.ordersHolding(ctx, tx, adj.SkuID, adj.WarehouseID)
	if err != nil {
		return err
	}
	reason := fmt.Sprintf("Counted stock is short: %d unit(s) of %s could not be blocked", -adj.DiffQty-adj.QuarantinedQty, adj.SkuID)
	if len(orders) > 0 {
		reason += ". Affected orders: " + strings.Join(orders, ", ")
	}
	return r.recordEvent(ctx, tx, r.caseEvent("CASE-STK-"+adj.AdjustmentID, caseStocktakeShortage, adj.AdjustmentID, adj.WarehouseID, reason,
		map[string]any{"skuId": adj.SkuID}))
}

func (r *InventoryRepository) ordersHolding(ctx context.Context, tx pgx.Tx, skuID, warehouseID string) ([]string, error) {
	holding := []string{statusActive, statusException, statusCommitted}
	if tx == nil {
		var orders []string
		for orderID, recs := range r.reservations {
			for _, rec := range recs {
				if rec.WarehouseID == warehouseID && slices.Contains(holding, rec.Status) &&
					slices.ContainsFunc(rec.Lines, func(l domain.ReserveLine) bool { return l.SkuID == skuID }) {
					orders = append(orders, orderID)
					break
				}
			}
		}
		slices.Sort(orders)
		return orders, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT order_id FROM inventory.reservations
		WHERE warehouse_id = $1 AND status = ANY($2) AND lines_json @> jsonb_build_array(jsonb_build_object('skuId', $3::text))
		ORDER BY order_id
	`, warehouseID, holding, skuID)
	if err != nil {
		return nil, dependency.Wrap(err)
	}
	orders, err := pgx.CollectRows(rows, pgx.RowTo[string])
	return orders, dependency.Wrap(err)
}

func (r *InventoryRepository) PickShortageIntakeSince(ctx context.Context) (time.Time, error) {
	if r.pool == nil {
		return r.pickIntakeSince, nil
	}
	var since time.Time
	err := r.pool.QueryRow(ctx, `SELECT activated_at FROM inventory.pick_shortage_intake`).Scan(&since)
	return since, dependency.Wrap(err)
}

func (r *InventoryRepository) RecordPickShortage(ctx context.Context, caseID, orderID, warehouseID, skuID string, qty int64) error {
	if caseID == "" || orderID == "" || warehouseID == "" || skuID == "" || qty <= 0 {
		return domain.ErrInvalidLines
	}
	digest := sha256.Sum256([]byte(caseID))
	now := r.now().UTC()
	stk := domain.Stocktake{
		StocktakeID: "STK-PICK-" + hex.EncodeToString(digest[:pickStocktakeIDBytes]), WarehouseID: warehouseID,
		Status: "SUBMITTED", StartedBy: pickShortageActor, Notes: "Picking shortage " + caseID, CreatedAt: now, CompletedAt: &now,
	}
	adj := domain.StockAdjustment{
		AdjustmentID: "ADJ-" + rand.Text(), StocktakeID: stk.StocktakeID, WarehouseID: warehouseID, SkuID: skuID, DiffQty: -qty,
		Status: adjustmentPending, MakerID: pickShortageActor, Reason: "Picking shortage reported in " + caseID, CreatedAt: now,
	}

	if r.pool == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		waiting := slices.ContainsFunc(r.reservations[orderID], func(rec *ReservationRecord) bool {
			return rec.WarehouseID == warehouseID && rec.Status == statusCommitted
		})
		if _, exists := r.stocktakes[stk.StocktakeID]; exists || !waiting {
			return nil
		}
		r.stocktakes[stk.StocktakeID] = &stk
		r.adjustments[adj.AdjustmentID] = &adj
		return r.quarantinePendingShortagesInMemory(skuID, warehouseID)
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	reservations, err := loadReservationsTx(ctx, tx, orderID, warehouseID)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(reservations, func(rec ReservationRecord) bool { return rec.Status == statusCommitted }) {
		return nil
	}
	claimed, err := tx.Exec(ctx, `
		INSERT INTO inventory.stocktakes (stocktake_id, warehouse_id, status, started_by, notes, created_at, completed_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (stocktake_id) DO NOTHING
	`, stk.StocktakeID, stk.WarehouseID, stk.Status, stk.StartedBy, stk.Notes, stk.CreatedAt, stk.CompletedAt)
	if err != nil {
		return dependency.Wrap(err)
	}
	if claimed.RowsAffected() == 0 {
		return nil
	}
	if err := insertAdjustment(ctx, tx, adj); err != nil {
		return err
	}
	if err := quarantinePendingShortages(ctx, tx, skuID, warehouseID); err != nil {
		return err
	}
	return dependency.Wrap(tx.Commit(ctx))
}

func insertAdjustment(ctx context.Context, tx pgx.Tx, adj domain.StockAdjustment) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO inventory.stock_adjustments (adjustment_id, stocktake_id, warehouse_id, sku_id, diff_qty, unit_cost_vnd, diff_amount_vnd, status, maker_id, reason, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
	`, adj.AdjustmentID, adj.StocktakeID, adj.WarehouseID, adj.SkuID, adj.DiffQty, adj.UnitCostVND, adj.DiffAmountVND, adj.Status, adj.MakerID, adj.Reason, adj.CreatedAt)
	return dependency.Wrap(err)
}
