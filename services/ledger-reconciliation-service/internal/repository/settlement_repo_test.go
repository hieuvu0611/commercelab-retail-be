package repository

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/internal/domain"
)

func TestMatchBatch_PropagatesErrorsAndPersistsMatchedAndDiscrepancy(t *testing.T) {
	ctx := context.Background()

	csvPayload := `transaction_ref,order_id,type,gross_amount_vnd,fee_amount_vnd,net_amount_vnd,transacted_at
TX-OK-001,ORD-100K,COLLECTION,100000,1000,99000,2026-11-16T15:00:00+07:00
TX-SHORT-002,ORD-660K,COLLECTION,660000,6600,650000,2026-11-16T15:30:00+07:00`

	t.Run("propagates error when ledger journal posting fails instead of ignoring it", func(t *testing.T) {
		ledgerRepo := NewLedgerRepository(nil)
		caseRepo := NewCaseRepository(nil)
		settleRepo := NewSettlementRepository(nil)
		recordCollection(t, ledgerRepo, "ORD-100K", 100000)
		recordCollection(t, ledgerRepo, "ORD-660K", 660000)

		// Remove required fee expense account 6410 so RecordJournalEntry returns ErrAccountNotFound.
		delete(ledgerRepo.accounts, "6410")

		batch, lines, err := domain.ParseSettlementCSV(strings.NewReader(csvPayload), "err.csv", "s3://err.csv", "finance-mgr", domain.ChannelGateway)
		if err != nil {
			t.Fatalf("parse csv: %v", err)
		}
		if _, _, err := settleRepo.ImportSettlementBatch(ctx, batch, lines); err != nil {
			t.Fatalf("import batch: %v", err)
		}

		_, err = settleRepo.MatchBatch(ctx, batch.BatchID, ledgerRepo, caseRepo, "finance-mgr")
		if !errors.Is(err, ErrAccountNotFound) {
			t.Fatalf("expected ErrAccountNotFound to propagate from MatchBatch, got %v", err)
		}

		storedBatch, err := settleRepo.GetSettlementBatch(ctx, batch.BatchID)
		if err != nil {
			t.Fatalf("get batch: %v", err)
		}
		if storedBatch.Status == "RECONCILED" || storedBatch.Status == "PARTIALLY_RECONCILED" {
			t.Fatalf("batch status must not advance on MatchBatch error, got %q", storedBatch.Status)
		}
	})

	t.Run("records cases, journal entries, and updates batch status on success", func(t *testing.T) {
		ledgerRepo := NewLedgerRepository(nil)
		caseRepo := NewCaseRepository(nil)
		settleRepo := NewSettlementRepository(nil)
		recordCollection(t, ledgerRepo, "ORD-100K", 100000)
		recordCollection(t, ledgerRepo, "ORD-660K", 660000)

		batch, lines, err := domain.ParseSettlementCSV(strings.NewReader(csvPayload), "ok.csv", "s3://ok.csv", "finance-mgr", domain.ChannelGateway)
		if err != nil {
			t.Fatalf("parse csv: %v", err)
		}
		if _, _, err := settleRepo.ImportSettlementBatch(ctx, batch, lines); err != nil {
			t.Fatalf("import batch: %v", err)
		}

		summary, err := settleRepo.MatchBatch(ctx, batch.BatchID, ledgerRepo, caseRepo, "finance-mgr")
		if err != nil {
			t.Fatalf("MatchBatch failed: %v", err)
		}
		if summary.MatchedLines != 1 || summary.DiscrepancyLines != 1 || summary.JournalEntriesCreated != 2 {
			t.Fatalf("unexpected match summary: %+v", summary)
		}
		if summary.BatchStatus != "PARTIALLY_RECONCILED" {
			t.Fatalf("expected PARTIALLY_RECONCILED, got %q", summary.BatchStatus)
		}

		cases, err := caseRepo.ListCases(ctx, CaseFilter{BatchID: batch.BatchID})
		if err != nil {
			t.Fatalf("list cases: %v", err)
		}
		if len(cases) != 1 || cases[0].OrderID != "ORD-660K" || cases[0].DiscrepancyVND != 3400 {
			t.Fatalf("expected 1 open 3400 VND discrepancy case for ORD-660K, got %+v", cases)
		}

		acc1388, err := ledgerRepo.GetAccount(ctx, "1388")
		if err != nil || acc1388.BalanceVND != 3400 {
			t.Fatalf("expected account 1388 balance 3400, got %+v (err=%v)", acc1388, err)
		}
	})
}

func recordCollection(t *testing.T, repo *LedgerRepository, orderID string, amountVND int64) {
	t.Helper()
	movement, entry, err := domain.PostMoneyEvent(domain.MoneyEvent{
		EventID: "evt-" + orderID, Kind: domain.KindCollection, Method: "PREPAID", OrderID: orderID, AmountVND: amountVND,
		OccurredAt: time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC),
	}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.RecordMovement(context.Background(), movement, entry); err != nil {
		t.Fatal(err)
	}
}

func TestMatchBatchRefusesASecondMatchAndClosesAMissingCaseByItself(t *testing.T) {
	ctx := context.Background()
	ledgerRepo, caseRepo, settleRepo := NewLedgerRepository(nil), NewCaseRepository(nil), NewSettlementRepository(nil)
	recordCollection(t, ledgerRepo, "O-A", 100000)
	recordCollection(t, ledgerRepo, "O-B", 200000)
	match := func(csv string) domain.BatchMatchSummary {
		t.Helper()
		batch, lines, err := domain.ParseSettlementCSV(strings.NewReader("transaction_ref,order_id,type,gross_amount_vnd,fee_amount_vnd,net_amount_vnd,transacted_at\n"+csv), "s.csv", "", "finance", domain.ChannelGateway)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := settleRepo.ImportSettlementBatch(ctx, batch, lines); err != nil {
			t.Fatal(err)
		}
		summary, err := settleRepo.MatchBatch(ctx, batch.BatchID, ledgerRepo, caseRepo, "finance")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := settleRepo.MatchBatch(ctx, batch.BatchID, ledgerRepo, caseRepo, "finance"); !errors.Is(err, ErrBatchAlreadyMatched) {
			t.Fatalf("second match = %v", err)
		}
		return summary
	}

	first := match("TX-A,O-A,COLLECTION,100000,1000,99000,2026-11-16")
	missing, err := caseRepo.GetCase(ctx, "case_missing_evt-O-B")
	if err != nil || first.BatchStatus != "PARTIALLY_RECONCILED" || missing.Kind != domain.CaseMissing || missing.Status != "OPEN" ||
		missing.DiscrepancyVND != 200000 || missing.ExpectedPayoutVND != 200000 || missing.LineNumber != 0 {
		t.Fatalf("first = %+v, missing = %+v, %v", first, missing, err)
	}
	_, entriesBefore, _ := ledgerRepo.ListJournalEntries(ctx, "", 50, 0)

	second := match("TX-B,O-B,COLLECTION,200000,2000,198000,2026-11-16")
	closed, err := caseRepo.GetCase(ctx, "case_missing_evt-O-B")
	if err != nil || closed.Status != "RESOLVED" || closed.ResolvedBy != "SYSTEM" || !strings.Contains(closed.ResolutionNotes, second.BatchID) {
		t.Fatalf("closed = %+v, %v", closed, err)
	}
	_, entriesAfter, _ := ledgerRepo.ListJournalEntries(ctx, "", 50, 0)
	if entriesAfter != entriesBefore+1 || second.BatchStatus != "RECONCILED" {
		t.Fatalf("entries %d -> %d, second = %+v", entriesBefore, entriesAfter, second)
	}
}
