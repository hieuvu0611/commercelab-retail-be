package repository

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/domain"
)

const (
	shortSKU = "SKU-BALO-BLACK-20L"
	shortWH  = "WH-HCM-01"
)

func commitUnits(t *testing.T, repo *InventoryRepository, orderID string, qty int64) {
	t.Helper()
	ctx := context.Background()
	if _, err := repo.ReserveForOrder(ctx, orderID, shortWH, []domain.ReserveLine{{SkuID: shortSKU, Quantity: qty}}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitOrderReservation(ctx, orderID); err != nil {
		t.Fatal(err)
	}
}

func countUnits(t *testing.T, repo *InventoryRepository, counted int64) domain.StockAdjustment {
	t.Helper()
	ctx := context.Background()
	stk, err := repo.CreateStocktake(ctx, shortWH, "counter", "")
	if err != nil {
		t.Fatal(err)
	}
	_, adjustments, err := repo.SubmitStocktakeCount(ctx, stk.StocktakeID, []domain.StocktakeLine{{SkuID: shortSKU, CountedOnHand: counted}})
	if err != nil || len(adjustments) != 1 {
		t.Fatalf("count = %+v, %v", adjustments, err)
	}
	return adjustments[0]
}

func bucket(t *testing.T, repo *InventoryRepository) domain.StockItem {
	t.Helper()
	st, ok, err := repo.GetStock(context.Background(), shortWH, shortSKU)
	if err != nil || !ok {
		t.Fatalf("stock: %v %v", ok, err)
	}
	return st
}

func casesOf(repo *InventoryRepository) []events.DomainEvent { return repo.PendingEvents() }

func decide(repo *InventoryRepository, adjustmentID, action string) error {
	first, err := repo.DecideStockAdjustment(context.Background(), adjustmentID, "manager", []string{"OPS_MGR"}, action, "")
	if errors.Is(err, domain.ErrSecondApproverRequired) || (err == nil && first.Status == "PENDING_APPROVAL") {
		_, err = repo.DecideStockAdjustment(context.Background(), adjustmentID, "finance-manager", []string{"FINANCE_MGR"}, action, "")
	}
	return err
}

func TestAShortageBeyondFreeStockBlocksWhatItCanAndOpensACase(t *testing.T) {
	repo := NewInventoryRepository(nil)
	commitUnits(t, repo, "O-SHORT", 8)

	adj := countUnits(t, repo, 4)

	if st := bucket(t, repo); st.Unsellable != 2 || st.Available() != 0 {
		t.Fatalf("after count: %+v", st)
	}
	if adj.QuarantinedQty != 2 {
		t.Fatalf("quarantined = %d, want 2", adj.QuarantinedQty)
	}
	opened := casesOf(repo)
	if len(opened) != 1 || opened[0].Payload["caseId"] != "CASE-STK-"+adj.AdjustmentID ||
		opened[0].Payload["caseType"] != "STOCKTAKE_SHORTAGE" || opened[0].Payload["referenceId"] != adj.AdjustmentID ||
		!strings.Contains(opened[0].Payload["reason"].(string), "O-SHORT") {
		t.Fatalf("case events = %+v", opened)
	}
	if err := decide(repo, adj.AdjustmentID, "APPROVE"); !errors.Is(err, domain.ErrShortageStillCommitted) {
		t.Fatalf("approve while committed = %v", err)
	}

	if _, err := repo.ReleaseCommittedReservation(context.Background(), "O-SHORT", "staff"); err != nil {
		t.Fatal(err)
	}
	if st := bucket(t, repo); st.Unsellable != 6 || st.Available() != 4 {
		t.Fatalf("after release: %+v", st)
	}
	if err := decide(repo, adj.AdjustmentID, "APPROVE"); err != nil {
		t.Fatal(err)
	}
	if st := bucket(t, repo); st.OnHand != 4 || st.Unsellable != 0 {
		t.Fatalf("after approval: %+v", st)
	}
}

func TestRejectingAShortageReleasesOnlyWhatWasBlocked(t *testing.T) {
	repo := NewInventoryRepository(nil)
	commitUnits(t, repo, "O-SHORT", 8)
	adj := countUnits(t, repo, 4)

	if err := decide(repo, adj.AdjustmentID, "REJECT"); err != nil {
		t.Fatal(err)
	}
	if st := bucket(t, repo); st.Unsellable != 0 || st.Committed != 8 || st.Available() != 2 {
		t.Fatalf("after rejection: %+v", st)
	}
}

func TestEveryWayOfFreeingStockFeedsThePendingShortage(t *testing.T) {
	ctx := context.Background()
	cases := map[string]func(t *testing.T, repo *InventoryRepository){
		"cancelled order": func(t *testing.T, repo *InventoryRepository) {
			if _, err := repo.ReleaseOrderReservation(ctx, "O-HELD"); err != nil {
				t.Fatal(err)
			}
		},
		"expired hold": func(t *testing.T, repo *InventoryRepository) {
			repo.SetClock(func() time.Time { return time.Now().Add(ReservationTTL + time.Minute) })
			if _, err := repo.ExpireDueReservations(ctx); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, free := range cases {
		t.Run(name, func(t *testing.T) {
			repo := NewInventoryRepository(nil)
			if _, err := repo.ReserveForOrder(ctx, "O-HELD", shortWH, []domain.ReserveLine{{SkuID: shortSKU, Quantity: 8}}); err != nil {
				t.Fatal(err)
			}
			countUnits(t, repo, 4)
			free(t, repo)
			if st := bucket(t, repo); st.Unsellable != 6 || st.Available() != 4 {
				t.Fatalf("after %s: %+v", name, st)
			}
		})
	}
}

func TestAShortageCoveredByFreeStockOpensNoCase(t *testing.T) {
	repo := NewInventoryRepository(nil)

	adj := countUnits(t, repo, 7)

	if adj.QuarantinedQty != 3 || len(casesOf(repo)) != 0 {
		t.Fatalf("quarantined %d, events %d", adj.QuarantinedQty, len(casesOf(repo)))
	}
	if err := decide(repo, adj.AdjustmentID, "APPROVE"); err != nil {
		t.Fatal(err)
	}
}

func TestAPickShortageBlocksTheMissingUnitsOnce(t *testing.T) {
	ctx := context.Background()
	repo := NewInventoryRepository(nil)
	commitUnits(t, repo, "O-PICK", 2)
	for range 2 {
		if err := repo.RecordPickShortage(ctx, "CASE-SHP-1-PICK_SHORTAGE-"+shortSKU, "O-PICK", shortWH, shortSKU, 3); err != nil {
			t.Fatal(err)
		}
	}
	if st := bucket(t, repo); st.Unsellable != 3 || st.Available() != 5 {
		t.Fatalf("after pick shortage: %+v", st)
	}
	pending, err := repo.ListStockAdjustments(ctx, []string{shortWH}, "PENDING_APPROVAL")
	if err != nil || len(pending) != 1 || pending[0].DiffQty != -3 || pending[0].UnitCostVND != 0 || pending[0].MakerID != "system:picking" {
		t.Fatalf("adjustments = %+v, %v", pending, err)
	}
	if len(casesOf(repo)) != 0 {
		t.Fatalf("a picking shortage already has its case: %+v", casesOf(repo))
	}
}

func TestAPickShortageOfAParcelNoLongerWaitingChangesNothing(t *testing.T) {
	ctx := context.Background()
	for name, settle := range map[string]func(repo *InventoryRepository) error{
		"cancelled": func(repo *InventoryRepository) error {
			_, err := repo.ReleaseCommittedReservation(ctx, "O-GONE", "staff")
			return err
		},
		"handed over": func(repo *InventoryRepository) error {
			_, err := repo.HandoverOrderShipment(ctx, "O-GONE")
			return err
		},
		"unknown order": nil,
	} {
		t.Run(name, func(t *testing.T) {
			repo := NewInventoryRepository(nil)
			orderID := "O-MISSING"
			if settle != nil {
				commitUnits(t, repo, "O-GONE", 2)
				if err := settle(repo); err != nil {
					t.Fatal(err)
				}
				orderID = "O-GONE"
			}
			before := bucket(t, repo)
			if err := repo.RecordPickShortage(ctx, "CASE-GONE", orderID, shortWH, shortSKU, 1); err != nil {
				t.Fatal(err)
			}
			pending, err := repo.ListStockAdjustments(ctx, []string{shortWH}, "")
			if st := bucket(t, repo); err != nil || len(pending) != 0 || st.Unsellable != before.Unsellable {
				t.Fatalf("stock %+v, adjustments %+v, %v", st, pending, err)
			}
		})
	}
}

func TestShortReceiptsRecordOneCaseAndCompleteReceiptsNone(t *testing.T) {
	ctx := context.Background()
	repo := NewInventoryRepository(nil)
	transfer := func(missing int64) *domain.WarehouseTransfer {
		trf, err := repo.CreateTransfer(ctx, shortWH, "WH-HN-01", "maker", "", []domain.ReserveLine{{SkuID: shortSKU, Quantity: 2}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := repo.DispatchTransfer(ctx, trf.TransferID, "maker"); err != nil {
			t.Fatal(err)
		}
		lines := []domain.TransferReceiveLine{{SkuID: shortSKU, ReceivedGoodQty: 2 - missing, MissingQty: missing}}
		for range 2 {
			trf, _, err = repo.ReceiveTransfer(ctx, trf.TransferID, "receiver", lines)
			if err != nil {
				t.Fatal(err)
			}
		}
		return trf
	}
	complete := transfer(0)
	if complete.ExceptionCaseID != "" || len(casesOf(repo)) != 0 {
		t.Fatalf("complete receipt opened %+v", casesOf(repo))
	}
	short := transfer(1)
	want := "CASE-TRF-" + short.TransferID
	if opened := casesOf(repo); short.ExceptionCaseID != want || len(opened) != 1 ||
		opened[0].Payload["caseId"] != want || opened[0].Payload["caseType"] != "TRANSFER_DISCREPANCY" ||
		opened[0].AggregateType != "Inventory" || opened[0].EventType != events.EventExceptionCaseOpened {
		t.Fatalf("short receipt: %q %+v", short.ExceptionCaseID, opened)
	}

	po, err := repo.CreatePurchaseOrder(ctx, domain.PurchaseOrder{
		POID: "PO-SHORT", SupplierID: "SUP-EVEREST-01", CreatedBy: "buyer",
		Lines: []domain.PurchaseOrderLine{{SkuID: shortSKU, OrderedQty: 5, UnitCostVND: 100}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ApprovePurchaseOrder(ctx, po.POID, "checker", []string{"PROCUREMENT_MGR"}); err != nil {
		t.Fatal(err)
	}
	insp, err := repo.RecordReceivingInspection(ctx, po.POID, "inspector", "", []domain.ReceivingInspectionLine{{SkuID: shortSKU, DeliveredQty: 3, PassedQty: 3}})
	if err != nil {
		t.Fatal(err)
	}
	if opened := casesOf(repo); len(opened) != 2 || opened[1].Payload["caseId"] != "CASE-RCV-"+insp.InspectionID ||
		opened[1].Payload["caseType"] != "RECEIVING_SHORTAGE" {
		t.Fatalf("short delivery events = %+v", opened)
	}
}
