//go:build integration

package repository

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/domain"
	"github.com/jackc/pgx/v5/pgxpool"
)

func heldOrder(t *testing.T, repo *InventoryRepository, sku string, qty int64, commit bool) string {
	t.Helper()
	orderID := uniqueID("IT-SHORT")
	if _, err := repo.ReserveForOrder(context.Background(), orderID, testWarehouse, []domain.ReserveLine{{SkuID: sku, Quantity: qty}}); err != nil {
		t.Fatal(err)
	}
	if commit {
		if _, err := repo.CommitOrderReservation(context.Background(), orderID); err != nil {
			t.Fatal(err)
		}
	}
	return orderID
}

func countSku(t *testing.T, repo *InventoryRepository, sku string, counted int64) domain.StockAdjustment {
	t.Helper()
	stk, err := repo.CreateStocktake(context.Background(), testWarehouse, "counter", "")
	if err != nil {
		t.Fatal(err)
	}
	_, adjustments, err := repo.SubmitStocktakeCount(context.Background(), stk.StocktakeID, []domain.StocktakeLine{{SkuID: sku, CountedOnHand: counted}})
	if err != nil || len(adjustments) != 1 {
		t.Fatalf("count = %+v, %v", adjustments, err)
	}
	return adjustments[0]
}

func approve(repo *InventoryRepository, adjustmentID string) error {
	first, err := repo.DecideStockAdjustment(context.Background(), adjustmentID, "manager", []string{"OPS_MGR"}, "APPROVE", "")
	if errors.Is(err, domain.ErrSecondApproverRequired) || (err == nil && first.Status == "PENDING_APPROVAL") {
		_, err = repo.DecideStockAdjustment(context.Background(), adjustmentID, "finance-manager", []string{"FINANCE_MGR"}, "APPROVE", "")
	}
	return err
}

func caseRows(t *testing.T, pool *pgxpool.Pool, caseID string) (int, string) {
	t.Helper()
	var n int
	var reason string
	if err := pool.QueryRow(context.Background(), `
		SELECT COUNT(*), COALESCE(MAX(payload->>'reason'), '') FROM inventory.outbox_events WHERE payload->>'caseId' = $1
	`, caseID).Scan(&n, &reason); err != nil {
		t.Fatal(err)
	}
	return n, reason
}

func TestAShortageOfCommittedStockAgainstPostgres(t *testing.T) {
	pool := integrationPool(t)
	repo := NewInventoryRepository(pool)
	sku := seedStock(t, pool, 10)
	orderID := heldOrder(t, repo, sku, 8, true)

	adj := countSku(t, repo, sku, 4)

	if st := stockOf(t, repo, sku); st.Unsellable != 2 || st.Available() != 0 || adj.QuarantinedQty != 2 {
		t.Fatalf("after count: %+v, quarantined %d", st, adj.QuarantinedQty)
	}
	if n, reason := caseRows(t, pool, "CASE-STK-"+adj.AdjustmentID); n != 1 || !strings.Contains(reason, orderID) {
		t.Fatalf("case rows %d, reason %q", n, reason)
	}
	if err := approve(repo, adj.AdjustmentID); !errors.Is(err, domain.ErrShortageStillCommitted) {
		t.Fatalf("approve while committed = %v", err)
	}
	if _, err := repo.ReleaseOrderReservation(context.Background(), orderID); err != nil {
		t.Fatal(err)
	}
	if st := stockOf(t, repo, sku); st.Unsellable != 6 {
		t.Fatalf("after release: %+v", st)
	}
	listed, err := repo.ListStockAdjustments(context.Background(), []string{testWarehouse}, "PENDING_APPROVAL")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range listed {
		if a.AdjustmentID == adj.AdjustmentID && a.QuarantinedQty != 6 {
			t.Fatalf("listed quarantined = %d", a.QuarantinedQty)
		}
	}
	if err := approve(repo, adj.AdjustmentID); err != nil {
		t.Fatal(err)
	}
	if st := stockOf(t, repo, sku); st.OnHand != 4 || st.Unsellable != 0 {
		t.Fatalf("after approval: %+v", st)
	}
}

func TestRejectingAShortageAgainstPostgresReleasesOnlyTheBlockedUnits(t *testing.T) {
	pool := integrationPool(t)
	repo := NewInventoryRepository(pool)
	sku := seedStock(t, pool, 10)
	heldOrder(t, repo, sku, 8, false)
	adj := countSku(t, repo, sku, 4)

	if _, err := repo.DecideStockAdjustment(context.Background(), adj.AdjustmentID, "manager", []string{"OPS_MGR"}, "REJECT", ""); err != nil {
		t.Fatal(err)
	}
	if st := stockOf(t, repo, sku); st.Unsellable != 0 || st.Reserved != 8 {
		t.Fatalf("after rejection: %+v", st)
	}
}

func TestApprovalRacingAReleaseAgainstPostgresNeverDeadlocks(t *testing.T) {
	pool := integrationPool(t)
	repo := NewInventoryRepository(pool)
	for range 10 {
		sku := seedStock(t, pool, 10)
		orderID := heldOrder(t, repo, sku, 8, true)
		adj := countSku(t, repo, sku, 4)

		errs := runConcurrently(2, func(i int) error {
			if i == 0 {
				_, err := repo.ReleaseOrderReservation(context.Background(), orderID)
				return err
			}
			return approve(repo, adj.AdjustmentID)
		})
		if errs[0] != nil || (errs[1] != nil && !errors.Is(errs[1], domain.ErrShortageStillCommitted)) {
			t.Fatalf("race: %v / %v", errs[0], errs[1])
		}
		if errs[1] != nil {
			if err := approve(repo, adj.AdjustmentID); err != nil {
				t.Fatal(err)
			}
		}
		if st := stockOf(t, repo, sku); st.OnHand != 4 || st.Unsellable != 0 || st.Committed != 0 {
			t.Fatalf("final: %+v", st)
		}
	}
}

func TestAPickShortageAgainstPostgresIsRecordedOnce(t *testing.T) {
	pool := integrationPool(t)
	repo := NewInventoryRepository(pool)
	sku := seedStock(t, pool, 10)
	orderID := heldOrder(t, repo, sku, 3, true)
	caseID := uniqueID("CASE-SHP")
	errs := runConcurrently(2, func(int) error {
		return repo.RecordPickShortage(context.Background(), caseID, orderID, testWarehouse, sku, 3)
	})
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if st := stockOf(t, repo, sku); st.Unsellable != 3 {
		t.Fatalf("after pick shortage: %+v", st)
	}
}

func TestAPickShortageOfACancelledOrderAgainstPostgresChangesNothing(t *testing.T) {
	pool := integrationPool(t)
	repo := NewInventoryRepository(pool)
	sku := seedStock(t, pool, 10)
	orderID := heldOrder(t, repo, sku, 3, true)
	if _, err := repo.ReleaseCommittedReservation(context.Background(), orderID, "staff"); err != nil {
		t.Fatal(err)
	}
	if err := repo.RecordPickShortage(context.Background(), uniqueID("CASE-SHP"), orderID, testWarehouse, sku, 1); err != nil {
		t.Fatal(err)
	}
	if st := stockOf(t, repo, sku); st.Unsellable != 0 {
		t.Fatalf("stock = %+v", st)
	}
}

func TestPickShortageIntakeStartsWhenTheMigrationRan(t *testing.T) {
	pool := integrationPool(t)
	since, err := NewInventoryRepository(pool).PickShortageIntakeSince(context.Background())
	if err != nil || since.IsZero() || since.After(time.Now().Add(time.Minute)) {
		t.Fatalf("since = %v, %v", since, err)
	}
}

func TestArrivingStockAgainstPostgresCoversAPendingShortage(t *testing.T) {
	pool := integrationPool(t)
	repo := NewInventoryRepository(pool)
	sku := seedStock(t, pool, 10)
	if _, err := pool.Exec(context.Background(), `INSERT INTO inventory.stock_items (sku_id, warehouse_id, on_hand) VALUES ($1, 'WH-HN-01', 3)`, sku); err != nil {
		t.Fatal(err)
	}
	heldOrder(t, repo, sku, 9, true)
	adj := countSku(t, repo, sku, 1)

	covered := func(step string, want int64) {
		t.Helper()
		var quarantined int64
		if err := pool.QueryRow(context.Background(), `SELECT quarantined_qty FROM inventory.stock_adjustments WHERE adjustment_id = $1`, adj.AdjustmentID).Scan(&quarantined); err != nil {
			t.Fatal(err)
		}
		if st := stockOf(t, repo, sku); st.Available() != 0 || st.Unsellable != want || quarantined != want {
			t.Fatalf("after %s: %+v, quarantined %d, want %d", step, st, quarantined, want)
		}
	}
	covered("count", 1)
	receiveOnPurchaseOrder(t, repo, uniqueID("IT-PO-IN"), sku, 2)
	covered("supplier receipt", 3)
	transferIn(t, repo, "WH-HN-01", testWarehouse, sku, 3)
	covered("transfer in", 6)
	passReturnQC(t, repo, testWarehouse, sku, uniqueID("IT-RET"), 1)
	covered("keyed return", 7)
	passReturnQC(t, repo, testWarehouse, sku, "", 1)
	covered("unkeyed return", 8)
	grown := stockOf(t, repo, sku).OnHand + 1
	surplus := countSku(t, repo, sku, grown)
	if err := approve(repo, surplus.AdjustmentID); err != nil {
		t.Fatal(err)
	}
	covered("approved surplus", 9)
}
func TestAShortTransferAgainstPostgresKeepsItsCaseWithTheReceipt(t *testing.T) {
	pool := integrationPool(t)
	repo := NewInventoryRepository(pool)
	ctx := context.Background()
	sku := seedStock(t, pool, 10)
	dispatched := func() string {
		trf, err := repo.CreateTransfer(ctx, testWarehouse, "WH-HN-01", "maker", "", []domain.ReserveLine{{SkuID: sku, Quantity: 2}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := repo.DispatchTransfer(ctx, trf.TransferID, "maker"); err != nil {
			t.Fatal(err)
		}
		return trf.TransferID
	}
	lines := []domain.TransferReceiveLine{{SkuID: sku, ReceivedGoodQty: 1, MissingQty: 1}}

	short := dispatched()
	trf, _, err := repo.ReceiveTransfer(ctx, short, "receiver", lines)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := caseRows(t, pool, "CASE-TRF-"+short); n != 1 || trf.ExceptionCaseID != "CASE-TRF-"+short {
		t.Fatalf("case rows %d, transfer case %q", n, trf.ExceptionCaseID)
	}

	rolledBack := dispatched()
	rejectReceipts(t, pool, rolledBack)
	if _, _, err := repo.ReceiveTransfer(ctx, rolledBack, "receiver", lines); err == nil {
		t.Fatal("rejected receipt succeeded")
	}
	if n, _ := caseRows(t, pool, "CASE-TRF-"+rolledBack); n != 0 {
		t.Fatalf("rolled back receipt left %d case rows", n)
	}
}

func rejectReceipts(t *testing.T, pool *pgxpool.Pool, transferID string) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		CREATE OR REPLACE FUNCTION inventory.it_reject_receipt() RETURNS trigger LANGUAGE plpgsql
		AS $$ BEGIN RAISE EXCEPTION 'receipt rejected by test'; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		CREATE TRIGGER it_reject_receipt BEFORE UPDATE ON inventory.warehouse_transfers
		FOR EACH ROW WHEN (OLD.transfer_id = '`+transferID+`') EXECUTE FUNCTION inventory.it_reject_receipt()`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DROP FUNCTION inventory.it_reject_receipt() CASCADE`); err != nil {
			t.Error(err)
		}
	})
}
