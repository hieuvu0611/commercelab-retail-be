package repository

import (
	"context"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/domain"
)

func receiveOnPurchaseOrder(t *testing.T, repo *InventoryRepository, poID, sku string, qty int64) {
	t.Helper()
	ctx := context.Background()
	po, err := repo.CreatePurchaseOrder(ctx, domain.PurchaseOrder{
		POID: poID, SupplierID: "SUP-EVEREST-01", CreatedBy: "buyer",
		Lines: []domain.PurchaseOrderLine{{SkuID: sku, OrderedQty: qty, UnitCostVND: 100}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ApprovePurchaseOrder(ctx, po.POID, "checker", []string{"PROCUREMENT_MGR"}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.RecordReceivingInspection(ctx, po.POID, "inspector", "", []domain.ReceivingInspectionLine{{SkuID: sku, DeliveredQty: qty, PassedQty: qty}}); err != nil {
		t.Fatal(err)
	}
}

func transferIn(t *testing.T, repo *InventoryRepository, from, to, sku string, qty int64) {
	t.Helper()
	ctx := context.Background()
	trf, err := repo.CreateTransfer(ctx, from, to, "maker", "", []domain.ReserveLine{{SkuID: sku, Quantity: qty}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DispatchTransfer(ctx, trf.TransferID, "maker"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.ReceiveTransfer(ctx, trf.TransferID, "receiver", []domain.TransferReceiveLine{{SkuID: sku, ReceivedGoodQty: qty}}); err != nil {
		t.Fatal(err)
	}
}

func passReturnQC(t *testing.T, repo *InventoryRepository, warehouse, sku, key string, qty int64) {
	t.Helper()
	ctx := context.Background()
	if _, err := repo.ReceiveReturnedItem(ctx, warehouse, sku, qty, ""); err != nil {
		t.Fatal(err)
	}
	st, err := repo.ApproveReturnQC(ctx, warehouse, sku, qty, key)
	if err != nil {
		t.Fatal(err)
	}
	current, _, err := repo.GetStock(ctx, warehouse, sku)
	if err != nil || st.Unsellable != current.Unsellable {
		t.Fatalf("QC answer %+v differs from stock %+v, %v", st, current, err)
	}
}

func TestArrivingStockCoversAPendingShortageBeforeItCanBeSold(t *testing.T) {
	arrivals := map[string]func(t *testing.T, repo *InventoryRepository){
		"supplier receipt": func(t *testing.T, repo *InventoryRepository) { receiveOnPurchaseOrder(t, repo, "PO-IN", shortSKU, 3) },
		"transfer in":      func(t *testing.T, repo *InventoryRepository) { transferIn(t, repo, "WH-HN-01", shortWH, shortSKU, 3) },
		"passed return":    func(t *testing.T, repo *InventoryRepository) { passReturnQC(t, repo, shortWH, shortSKU, "RET-1", 3) },
		"approved surplus": func(t *testing.T, repo *InventoryRepository) {
			surplus := countUnits(t, repo, 13)
			if err := decide(repo, surplus.AdjustmentID, "APPROVE"); err != nil {
				t.Fatal(err)
			}
		},
		"passed return without key": func(t *testing.T, repo *InventoryRepository) {
			passReturnQC(t, repo, shortWH, shortSKU, "", 3)
		},
	}
	for name, arrive := range arrivals {
		t.Run(name, func(t *testing.T) {
			repo := NewInventoryRepository(nil)
			commitUnits(t, repo, "O-SHORT", 8)
			adj := countUnits(t, repo, 4)

			arrive(t, repo)

			if st := bucket(t, repo); st.Available() != 0 || st.Unsellable != 5 {
				t.Fatalf("after %s: %+v", name, st)
			}
			pending, err := repo.ListStockAdjustments(context.Background(), []string{shortWH}, "PENDING_APPROVAL")
			if err != nil || len(pending) != 1 || pending[0].AdjustmentID != adj.AdjustmentID || pending[0].QuarantinedQty != 5 {
				t.Fatalf("adjustments = %+v, %v", pending, err)
			}
		})
	}
}
