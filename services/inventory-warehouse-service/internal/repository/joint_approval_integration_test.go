//go:build integration

package repository

import (
	"context"
	"errors"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/domain"
)

func decideAs(repo *InventoryRepository, adjustmentID, approverID, role, action string) (domain.StockAdjustment, error) {
	return repo.DecideStockAdjustment(context.Background(), adjustmentID, approverID, []string{role}, action, "")
}

func listedAdjustment(t *testing.T, repo *InventoryRepository, adjustmentID string) domain.StockAdjustment {
	t.Helper()
	list, err := repo.ListStockAdjustments(context.Background(), []string{testWarehouse}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, adj := range list {
		if adj.AdjustmentID == adjustmentID {
			return adj
		}
	}
	t.Fatalf("adjustment %s is not listed", adjustmentID)
	return domain.StockAdjustment{}
}

func TestALargeAdjustmentNeedsTwoPeopleAgainstPostgres(t *testing.T) {
	pool := integrationPool(t)
	repo := NewInventoryRepository(pool)
	sku := seedStock(t, pool, 10)
	adj := countSku(t, repo, sku, 4)

	if _, err := decideAs(repo, adj.AdjustmentID, "wh", "WAREHOUSE_MGR", "APPROVE"); !errors.Is(err, domain.ErrJointApprovalRole) {
		t.Fatalf("warehouse manager = %v", err)
	}
	if _, err := decideAs(repo, adj.AdjustmentID, "counter", "OPS_MGR", "APPROVE"); err == nil {
		t.Fatal("the requester approved")
	}
	first, err := decideAs(repo, adj.AdjustmentID, "ops-1", "OPS_MGR", "APPROVE")
	if err != nil || first.Status != "PENDING_APPROVAL" || first.FirstCheckerID != "ops-1" || first.FirstCheckerRole != "OPS_MGR" || first.CheckerID != "" {
		t.Fatalf("first approval = %+v, %v", first, err)
	}
	if st := stockOf(t, repo, sku); st.OnHand != 10 {
		t.Fatalf("stock moved after one approval: %+v", st)
	}
	if got := listedAdjustment(t, repo, adj.AdjustmentID); got.FirstCheckerID != "ops-1" || got.FirstCheckerRole != "OPS_MGR" || got.Status != "PENDING_APPROVAL" {
		t.Fatalf("listed = %+v", got)
	}
	if _, err := decideAs(repo, adj.AdjustmentID, "ops-1", "FINANCE_MGR", "APPROVE"); !errors.Is(err, domain.ErrSecondApproverRequired) {
		t.Fatalf("same person twice = %v", err)
	}
	if _, err := decideAs(repo, adj.AdjustmentID, "ops-2", "OPS_MGR", "APPROVE"); !errors.Is(err, domain.ErrJointApprovalRole) {
		t.Fatalf("same role twice = %v", err)
	}
	second, err := decideAs(repo, adj.AdjustmentID, "fin-1", "FINANCE_MGR", "APPROVE")
	if err != nil || second.Status != "APPROVED" || second.CheckerID != "fin-1" || second.FirstCheckerID != "ops-1" {
		t.Fatalf("second approval = %+v, %v", second, err)
	}
	if st := stockOf(t, repo, sku); st.OnHand != 4 {
		t.Fatalf("after both approvals: %+v", st)
	}
	if _, err := decideAs(repo, adj.AdjustmentID, "ops-2", "OPS_MGR", "APPROVE"); !errors.Is(err, domain.ErrAdjustmentNotPending) {
		t.Fatalf("third approval = %v", err)
	}
	if st := stockOf(t, repo, sku); st.OnHand != 4 {
		t.Fatalf("stock moved twice: %+v", st)
	}
}

func TestTheFirstApproverMayStillRejectAgainstPostgres(t *testing.T) {
	pool := integrationPool(t)
	repo := NewInventoryRepository(pool)
	sku := seedStock(t, pool, 10)
	adj := countSku(t, repo, sku, 4)

	if _, err := decideAs(repo, adj.AdjustmentID, "ops-1", "OPS_MGR", "APPROVE"); err != nil {
		t.Fatal(err)
	}
	rejected, err := decideAs(repo, adj.AdjustmentID, "ops-1", "OPS_MGR", "REJECT")
	if err != nil || rejected.Status != "REJECTED" {
		t.Fatalf("reject = %+v, %v", rejected, err)
	}
	if st := stockOf(t, repo, sku); st.OnHand != 10 || st.Unsellable != 0 {
		t.Fatalf("after rejection: %+v", st)
	}
}

func TestASmallAdjustmentNeedsOneWarehouseManagerAgainstPostgres(t *testing.T) {
	pool := integrationPool(t)
	repo := NewInventoryRepository(pool)
	sku := seedStock(t, pool, 10)
	adj := countSku(t, repo, sku, 8)

	decided, err := decideAs(repo, adj.AdjustmentID, "wh", "WAREHOUSE_MGR", "APPROVE")
	if err != nil || decided.Status != "APPROVED" {
		t.Fatalf("approval = %+v, %v", decided, err)
	}
	if st := stockOf(t, repo, sku); st.OnHand != 8 {
		t.Fatalf("after approval: %+v", st)
	}
}
