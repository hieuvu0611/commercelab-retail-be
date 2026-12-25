//go:build integration

package repository

import (
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/domain"
)

func TestRejectedPurchaseOrderReopensOrSupersedesInPostgres(t *testing.T) {
	pool := integrationPool(t)
	repo := NewInventoryRepository(pool)
	ctx := t.Context()
	sku := seedStock(t, pool, 4)
	const supplierID = "SUP-EVEREST-01"
	raise := func() domain.ReplenishmentRequest {
		t.Helper()
		request, err := repo.CreateReplenishmentRequest(ctx, domain.ReplenishmentRequest{
			WarehouseID: testWarehouse, SkuID: sku, Quantity: 7, Reason: "low", RequestedBy: "staff",
		})
		if err != nil {
			t.Fatal(err)
		}
		return request
	}
	order := func(requestID string) string {
		t.Helper()
		ordered, err := repo.OrderReplenishmentRequest(ctx, requestID, domain.ReplenishmentOrder{SupplierID: supplierID, UnitCostVND: 1000, CreatedBy: "buyer"})
		if err != nil {
			t.Fatal(err)
		}
		return ordered.POID
	}
	reject := func(poID string) {
		t.Helper()
		if _, err := repo.RejectPurchaseOrder(ctx, poID, "manager", "price"); err != nil {
			t.Fatal(err)
		}
	}
	read := func(requestID string) domain.ReplenishmentRequest {
		t.Helper()
		request, _, err := repo.GetReplenishmentRequest(ctx, requestID)
		if err != nil {
			t.Fatal(err)
		}
		return request
	}

	first := raise()
	if _, err := repo.DecideReplenishmentRequest(ctx, first.RequestID, "manager", domain.ReplenishmentApproved, ""); err != nil {
		t.Fatal(err)
	}
	firstPO := order(first.RequestID)
	reject(firstPO)
	if got := read(first.RequestID); got.Status != domain.ReplenishmentApproved || got.POID != "" {
		t.Fatalf("reopened = %+v", got)
	}
	po, _, err := repo.GetPurchaseOrder(ctx, firstPO)
	if err != nil || po.ReplenishmentRequestID != first.RequestID {
		t.Fatalf("purchase order = %+v, %v", po, err)
	}

	secondPO := order(first.RequestID)
	newer := raise()
	reject(secondPO)
	if got := read(first.RequestID); got.Status != domain.ReplenishmentCancelled || got.CancellationCode != domain.CancellationSuperseded {
		t.Fatalf("superseded = %+v", got)
	}
	if _, err := repo.CancelReplenishmentRequest(ctx, newer.RequestID, "staff", "not needed", false); err != nil {
		t.Fatal(err)
	}
	if got := read(newer.RequestID); got.Status != domain.ReplenishmentCancelled || got.CancellationReason != "not needed" || got.CancelledAt == nil {
		t.Fatalf("cancelled = %+v", got)
	}
}
