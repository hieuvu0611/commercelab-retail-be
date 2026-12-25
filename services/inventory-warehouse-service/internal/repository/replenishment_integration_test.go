//go:build integration

package repository

import (
	"errors"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/domain"
)

func TestReplenishmentAgainstPostgres(t *testing.T) {
	pool := integrationPool(t)
	repo := NewInventoryRepository(pool)
	ctx := t.Context()
	sku := seedStock(t, pool, 4)

	findRow := func(defaultLevel int64) (domain.LowStockItem, bool) {
		t.Helper()
		items, err := repo.ListLowStock(ctx, testWarehouse, defaultLevel)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item.SkuID == sku {
				return item, true
			}
		}
		return domain.LowStockItem{}, false
	}
	if row, ok := findRow(4); !ok || row.Available != 4 || row.CustomLevel {
		t.Fatalf("default level: %+v %v", row, ok)
	}
	if err := repo.SetReorderLevel(ctx, testWarehouse, sku, 1, "buyer"); err != nil {
		t.Fatal(err)
	}
	if _, ok := findRow(4); ok {
		t.Fatal("custom level 1 must hide 4 units")
	}
	if err := repo.SetReorderLevel(ctx, testWarehouse, sku, 9, "buyer"); err != nil {
		t.Fatal(err)
	}

	raiseErrors := runConcurrently(2, func(_ int) error {
		_, err := repo.CreateReplenishmentRequest(ctx, domain.ReplenishmentRequest{
			WarehouseID: testWarehouse, SkuID: sku, Quantity: 7, Reason: "low", RequestedBy: "staff",
		})
		return err
	})
	requireOneSuccess(t, raiseErrors, domain.ErrReplenishmentAlreadyOpen.Error())
	row, ok := findRow(4)
	if !ok || !row.CustomLevel || row.ReorderLevel != 9 || row.OpenRequestStatus != domain.ReplenishmentPending {
		t.Fatalf("row with open request: %+v %v", row, ok)
	}
	id := row.OpenRequestID

	if _, err := repo.DecideReplenishmentRequest(ctx, id, "staff", domain.ReplenishmentApproved, ""); !errors.Is(err, domain.ErrReplenishmentSelfDecision) {
		t.Fatalf("self approval: %v", err)
	}
	if _, err := repo.DecideReplenishmentRequest(ctx, id, "manager", domain.ReplenishmentApproved, "ok"); err != nil {
		t.Fatal(err)
	}
	order := domain.ReplenishmentOrder{SupplierID: "SUP-EVEREST-01", UnitCostVND: 500, CreatedBy: "buyer"}
	convertErrors := runConcurrently(4, func(_ int) error {
		_, err := repo.OrderReplenishmentRequest(ctx, id, order)
		return err
	})
	requireOneSuccess(t, convertErrors, domain.ErrReplenishmentState.Error())

	stored, found, err := repo.GetReplenishmentRequest(ctx, id)
	if err != nil || !found || stored.Status != domain.ReplenishmentOrdered || stored.POID == "" || stored.DecisionNote != "ok" {
		t.Fatalf("stored request: %+v %v %v", stored, found, err)
	}
	var orderLines int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM purchase_order_lines WHERE sku_id = $1`, sku).Scan(&orderLines); err != nil || orderLines != 1 {
		t.Fatalf("purchase order lines = %d, %v", orderLines, err)
	}
	listed, err := repo.ListReplenishmentRequests(ctx, []string{testWarehouse}, domain.ReplenishmentOrdered)
	if err != nil || len(listed) == 0 {
		t.Fatalf("list: %d %v", len(listed), err)
	}
}
