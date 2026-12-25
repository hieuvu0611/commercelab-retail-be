package repository

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"sort"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	uniqueViolationCode     = "23505"
	replenishmentOpenIndex  = "uq_replenishment_open"
	replenishmentSelectBase = `
		SELECT request_id, warehouse_id, sku_id, quantity, reason, status, requested_by,
		       decided_by, decided_at, decision_note, COALESCE(po_id, ''), created_at, updated_at,
		       cancelled_by, cancelled_at, cancellation_reason, cancellation_code
		FROM replenishment_requests`
)

type reorderKey struct{ warehouse, sku string }

func (r *InventoryRepository) ListLowStock(ctx context.Context, warehouseID string, defaultLevel int64) ([]domain.LowStockItem, error) {
	if r.pool == nil {
		return r.listLowStockInMemory(warehouseID, defaultLevel), nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT s.sku_id, s.warehouse_id, s.on_hand, s.unsellable, s.reserved, s.committed,
		       COALESCE(l.reorder_level, $2), l.reorder_level IS NOT NULL,
		       COALESCE(q.request_id, ''), COALESCE(q.status, '')
		FROM stock_items s
		LEFT JOIN reorder_levels l ON l.warehouse_id = s.warehouse_id AND l.sku_id = s.sku_id
		LEFT JOIN replenishment_requests q ON q.warehouse_id = s.warehouse_id AND q.sku_id = s.sku_id
		     AND q.status IN ('PENDING', 'APPROVED')
		WHERE s.warehouse_id = $1
		ORDER BY s.sku_id
	`, warehouseID, defaultLevel)
	if err != nil {
		return nil, dependency.Wrap(err)
	}
	defer rows.Close()
	items := make([]domain.LowStockItem, 0)
	for rows.Next() {
		var item domain.LowStockItem
		var stock domain.StockItem
		if err := rows.Scan(&item.SkuID, &item.WarehouseID, &stock.OnHand, &stock.Unsellable, &stock.Reserved, &stock.Committed,
			&item.ReorderLevel, &item.CustomLevel, &item.OpenRequestID, &item.OpenRequestStatus); err != nil {
			return nil, dependency.Wrap(err)
		}
		item.Available = stock.Available()
		if item.Available <= item.ReorderLevel {
			items = append(items, item)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, dependency.Wrap(err)
	}
	return items, nil
}

func (r *InventoryRepository) listLowStockInMemory(warehouseID string, defaultLevel int64) []domain.LowStockItem {
	r.mu.Lock()
	defer r.mu.Unlock()
	items := make([]domain.LowStockItem, 0)
	for _, stock := range r.engine.List(warehouseID) {
		level, custom := r.reorderLevels[reorderKey{warehouseID, stock.SkuID}]
		if !custom {
			level = defaultLevel
		}
		if stock.Available() > level {
			continue
		}
		item := domain.LowStockItem{
			SkuID: stock.SkuID, WarehouseID: warehouseID, Available: stock.Available(), ReorderLevel: level, CustomLevel: custom,
		}
		if open, ok := r.openReplenishmentInMemory(warehouseID, stock.SkuID); ok {
			item.OpenRequestID, item.OpenRequestStatus = open.RequestID, open.Status
		}
		items = append(items, item)
	}
	return items
}

func (r *InventoryRepository) openReplenishmentInMemory(warehouseID, skuID string) (domain.ReplenishmentRequest, bool) {
	for _, request := range r.replenishments {
		if request.WarehouseID == warehouseID && request.SkuID == skuID && domain.IsOpenReplenishment(request.Status) {
			return request, true
		}
	}
	return domain.ReplenishmentRequest{}, false
}

func (r *InventoryRepository) requireStockRecord(ctx context.Context, warehouseID, skuID string) error {
	_, found, err := r.GetStock(ctx, warehouseID, skuID)
	if err != nil {
		return err
	}
	if !found {
		return domain.ErrStockRecordNotFound
	}
	return nil
}

func (r *InventoryRepository) SetReorderLevel(ctx context.Context, warehouseID, skuID string, level int64, actorID string) error {
	if err := r.requireStockRecord(ctx, warehouseID, skuID); err != nil {
		return err
	}
	if r.pool == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.reorderLevels[reorderKey{warehouseID, skuID}] = level
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		INSERT INTO reorder_levels (warehouse_id, sku_id, reorder_level, updated_by, updated_at)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (warehouse_id, sku_id)
		DO UPDATE SET reorder_level = EXCLUDED.reorder_level, updated_by = EXCLUDED.updated_by, updated_at = EXCLUDED.updated_at
	`, warehouseID, skuID, level, actorID, r.now().UTC())
	if err != nil {
		return dependency.Wrap(err)
	}
	return nil
}

func (r *InventoryRepository) CreateReplenishmentRequest(ctx context.Context, request domain.ReplenishmentRequest) (domain.ReplenishmentRequest, error) {
	if err := r.requireStockRecord(ctx, request.WarehouseID, request.SkuID); err != nil {
		return domain.ReplenishmentRequest{}, err
	}
	now := r.now().UTC()
	request.RequestID = "RR-" + rand.Text()[:12]
	request.Status = domain.ReplenishmentPending
	request.CreatedAt, request.UpdatedAt = now, now

	if r.pool == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		if _, open := r.openReplenishmentInMemory(request.WarehouseID, request.SkuID); open {
			return domain.ReplenishmentRequest{}, domain.ErrReplenishmentAlreadyOpen
		}
		r.replenishments[request.RequestID] = request
		return request, nil
	}

	_, err := r.pool.Exec(ctx, `
		INSERT INTO replenishment_requests (request_id, warehouse_id, sku_id, quantity, reason, status, requested_by, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`, request.RequestID, request.WarehouseID, request.SkuID, request.Quantity, request.Reason, request.Status,
		request.RequestedBy, request.CreatedAt, request.UpdatedAt)
	if isOpenReplenishmentConflict(err) {
		return domain.ReplenishmentRequest{}, domain.ErrReplenishmentAlreadyOpen
	}
	if err != nil {
		return domain.ReplenishmentRequest{}, dependency.Wrap(err)
	}
	return request, nil
}

func scanReplenishment(row pgx.Row) (domain.ReplenishmentRequest, error) {
	var request domain.ReplenishmentRequest
	err := row.Scan(&request.RequestID, &request.WarehouseID, &request.SkuID, &request.Quantity, &request.Reason,
		&request.Status, &request.RequestedBy, &request.DecidedBy, &request.DecidedAt, &request.DecisionNote,
		&request.POID, &request.CreatedAt, &request.UpdatedAt,
		&request.CancelledBy, &request.CancelledAt, &request.CancellationReason, &request.CancellationCode)
	return request, err
}

func (r *InventoryRepository) GetReplenishmentRequest(ctx context.Context, requestID string) (domain.ReplenishmentRequest, bool, error) {
	if r.pool == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		request, ok := r.replenishments[requestID]
		return request, ok, nil
	}
	request, err := scanReplenishment(r.pool.QueryRow(ctx, replenishmentSelectBase+" WHERE request_id = $1", requestID))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ReplenishmentRequest{}, false, nil
	}
	if err != nil {
		return domain.ReplenishmentRequest{}, false, dependency.Wrap(err)
	}
	return request, true, nil
}

func (r *InventoryRepository) ListReplenishmentRequests(ctx context.Context, warehouses []string, status string) ([]domain.ReplenishmentRequest, error) {
	list := make([]domain.ReplenishmentRequest, 0)
	if r.pool == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, request := range r.replenishments {
			if (warehouses == nil || slices.Contains(warehouses, request.WarehouseID)) && (status == "" || request.Status == status) {
				list = append(list, request)
			}
		}
		sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt.After(list[j].CreatedAt) })
		return list, nil
	}
	rows, err := r.pool.Query(ctx, replenishmentSelectBase+`
		WHERE ($1::text[] IS NULL OR warehouse_id = ANY($1::text[])) AND ($2 = '' OR status = $2)
		ORDER BY created_at DESC, request_id`, warehouses, status)
	if err != nil {
		return nil, dependency.Wrap(err)
	}
	defer rows.Close()
	for rows.Next() {
		request, err := scanReplenishment(rows)
		if err != nil {
			return nil, dependency.Wrap(err)
		}
		list = append(list, request)
	}
	if err := rows.Err(); err != nil {
		return nil, dependency.Wrap(err)
	}
	return list, nil
}

func (r *InventoryRepository) DecideReplenishmentRequest(ctx context.Context, requestID, deciderID, decision, note string) (domain.ReplenishmentRequest, error) {
	if decision != domain.ReplenishmentApproved && decision != domain.ReplenishmentRejected {
		return domain.ReplenishmentRequest{}, domain.ErrReplenishmentState
	}
	return r.changeReplenishment(ctx, requestID, func(_ pgx.Tx, request domain.ReplenishmentRequest) (domain.ReplenishmentRequest, error) {
		if err := domain.CanDecideReplenishment(request, deciderID); err != nil {
			return domain.ReplenishmentRequest{}, err
		}
		now := r.now().UTC()
		request.Status, request.DecidedBy, request.DecidedAt, request.DecisionNote = decision, deciderID, &now, note
		return request, nil
	})
}

func (r *InventoryRepository) OrderReplenishmentRequest(ctx context.Context, requestID string, order domain.ReplenishmentOrder) (domain.ReplenishmentRequest, error) {
	if _, found, err := r.GetSupplier(ctx, order.SupplierID); err != nil {
		return domain.ReplenishmentRequest{}, err
	} else if !found {
		return domain.ReplenishmentRequest{}, domain.ErrSupplierNotFound
	}
	return r.changeReplenishment(ctx, requestID, func(tx pgx.Tx, request domain.ReplenishmentRequest) (domain.ReplenishmentRequest, error) {
		if request.Status != domain.ReplenishmentApproved {
			return domain.ReplenishmentRequest{}, domain.ErrReplenishmentState
		}
		po, err := r.preparePurchaseOrder(domain.PurchaseOrder{
			SupplierID: order.SupplierID, WarehouseID: request.WarehouseID, CreatedBy: order.CreatedBy, Notes: order.Notes,
			Lines:                  []domain.PurchaseOrderLine{{SkuID: request.SkuID, OrderedQty: request.Quantity, UnitCostVND: order.UnitCostVND}},
			ReplenishmentRequestID: request.RequestID,
		})
		if err != nil {
			return domain.ReplenishmentRequest{}, err
		}
		if tx == nil {
			r.storePurchaseOrderInMemory(po)
		} else if err := insertPurchaseOrder(ctx, tx, po); err != nil {
			return domain.ReplenishmentRequest{}, err
		}
		request.Status, request.POID = domain.ReplenishmentOrdered, po.POID
		return request, nil
	})
}

func (r *InventoryRepository) CancelReplenishmentRequest(ctx context.Context, requestID, actorID, reason string, isApprover bool) (domain.ReplenishmentRequest, error) {
	return r.changeReplenishment(ctx, requestID, func(_ pgx.Tx, request domain.ReplenishmentRequest) (domain.ReplenishmentRequest, error) {
		if err := domain.CanCancelReplenishment(request, actorID, isApprover); err != nil {
			return domain.ReplenishmentRequest{}, err
		}
		now := r.now().UTC()
		request.Status = domain.ReplenishmentCancelled
		request.CancelledBy, request.CancelledAt, request.CancellationReason = actorID, &now, reason
		return request, nil
	})
}

func updateReplenishment(ctx context.Context, tx pgx.Tx, next domain.ReplenishmentRequest) error {
	_, err := tx.Exec(ctx, `
		UPDATE replenishment_requests
		SET status = $1, decided_by = $2, decided_at = $3, decision_note = $4, po_id = NULLIF($5, ''), updated_at = $6,
		    cancelled_by = $7, cancelled_at = $8, cancellation_reason = $9, cancellation_code = $10
		WHERE request_id = $11
	`, next.Status, next.DecidedBy, next.DecidedAt, next.DecisionNote, next.POID, next.UpdatedAt,
		next.CancelledBy, next.CancelledAt, next.CancellationReason, next.CancellationCode, next.RequestID)
	return err
}

func (r *InventoryRepository) superseded(request domain.ReplenishmentRequest, actorID string) domain.ReplenishmentRequest {
	now := r.now().UTC()
	request.Status, request.POID, request.UpdatedAt = domain.ReplenishmentCancelled, "", now
	request.CancelledBy, request.CancelledAt, request.CancellationCode = actorID, &now, domain.CancellationSuperseded
	return request
}

func (r *InventoryRepository) reopened(request domain.ReplenishmentRequest) domain.ReplenishmentRequest {
	request.Status, request.POID, request.UpdatedAt = domain.ReplenishmentApproved, "", r.now().UTC()
	return request
}

func (r *InventoryRepository) reopenReplenishmentInMemory(poID, actorID string) {
	for id, request := range r.replenishments {
		if request.POID != poID {
			continue
		}
		if _, open := r.openReplenishmentInMemory(request.WarehouseID, request.SkuID); open {
			r.replenishments[id] = r.superseded(request, actorID)
			return
		}
		r.replenishments[id] = r.reopened(request)
		return
	}
}

func (r *InventoryRepository) reopenReplenishment(ctx context.Context, tx pgx.Tx, poID, actorID string) error {
	request, err := scanReplenishment(tx.QueryRow(ctx, replenishmentSelectBase+" WHERE po_id = $1 FOR UPDATE", poID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return dependency.Wrap(err)
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return dependency.Wrap(err)
	}
	err = updateReplenishment(ctx, savepoint, r.reopened(request))
	if err == nil {
		if err := savepoint.Commit(ctx); err != nil {
			return dependency.Wrap(err)
		}
		return nil
	}
	if !isOpenReplenishmentConflict(err) {
		return dependency.Wrap(err)
	}
	if err := savepoint.Rollback(ctx); err != nil {
		return dependency.Wrap(err)
	}
	if err := updateReplenishment(ctx, tx, r.superseded(request, actorID)); err != nil {
		return dependency.Wrap(err)
	}
	return nil
}

func isOpenReplenishmentConflict(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == uniqueViolationCode && pgErr.ConstraintName == replenishmentOpenIndex
}

type replenishmentChange func(pgx.Tx, domain.ReplenishmentRequest) (domain.ReplenishmentRequest, error)

func (r *InventoryRepository) changeReplenishment(ctx context.Context, requestID string, apply replenishmentChange) (domain.ReplenishmentRequest, error) {
	if r.pool == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		current, ok := r.replenishments[requestID]
		if !ok {
			return domain.ReplenishmentRequest{}, domain.ErrReplenishmentNotFound
		}
		next, err := apply(nil, current)
		if err != nil {
			return domain.ReplenishmentRequest{}, err
		}
		next.UpdatedAt = r.now().UTC()
		r.replenishments[requestID] = next
		return next, nil
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.ReplenishmentRequest{}, dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	current, err := scanReplenishment(tx.QueryRow(ctx, replenishmentSelectBase+" WHERE request_id = $1 FOR UPDATE", requestID))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ReplenishmentRequest{}, domain.ErrReplenishmentNotFound
	}
	if err != nil {
		return domain.ReplenishmentRequest{}, dependency.Wrap(err)
	}
	next, err := apply(tx, current)
	if err != nil {
		return domain.ReplenishmentRequest{}, err
	}
	next.UpdatedAt = r.now().UTC()
	if err := updateReplenishment(ctx, tx, next); err != nil {
		return domain.ReplenishmentRequest{}, dependency.Wrap(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.ReplenishmentRequest{}, dependency.Wrap(err)
	}
	return next, nil
}
