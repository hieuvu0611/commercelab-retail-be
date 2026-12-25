//go:build integration

package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/db"
	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/internal/domain"
	"github.com/jackc/pgx/v5/pgxpool"
)

func ledgerPool(t *testing.T) (context.Context, *pgxpool.Pool, string) {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL_LEDGER")
	if dsn == "" {
		t.Skip("DATABASE_URL_LEDGER is not set; run `make test-integration`")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	t.Cleanup(cancel)
	pool, err := db.ConnectPostgres(ctx, dsn)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(pool.Close)
	run := fmt.Sprintf("it%d", time.Now().UnixNano()%1_000_000_000)
	t.Cleanup(func() { removeRun(t, pool, run) })
	return ctx, pool, run
}

func removeRun(t *testing.T, pool *pgxpool.Pool, run string) {
	t.Helper()
	const entries = `SELECT entry_id FROM ledger.journal_entries WHERE reference_id LIKE '%'||$1||'%' OR description LIKE '%'||$1||'%'`
	const batches = `SELECT batch_id FROM ledger.settlement_lines WHERE order_id LIKE '%'||$1||'%'`
	for _, statement := range []string{
		`UPDATE ledger.accounts a SET balance_vnd = a.balance_vnd - d.delta
			FROM (SELECT p.account_code, SUM(CASE WHEN (x.account_type IN ('ASSET', 'EXPENSE')) = (p.direction = 'DEBIT') THEN p.amount_vnd ELSE -p.amount_vnd END) AS delta
				FROM ledger.ledger_postings p JOIN ledger.accounts x USING (account_code)
				WHERE p.entry_id IN (` + entries + `) GROUP BY p.account_code) d
			WHERE a.account_code = d.account_code`,
		`DELETE FROM ledger.payment_movements WHERE order_id LIKE '%'||$1||'%'`,
		`DELETE FROM ledger.journal_entries WHERE entry_id IN (` + entries + `)`,
		`DELETE FROM ledger.settlement_batches WHERE batch_id IN (` + batches + `)`,
	} {
		if _, err := pool.Exec(context.Background(), statement, run); err != nil {
			t.Errorf("clean up: %v", err)
		}
	}
}

func balanceOf(t *testing.T, ctx context.Context, repo *LedgerRepository, code string) int64 {
	t.Helper()
	account, err := repo.GetAccount(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	return account.BalanceVND
}

func count(t *testing.T, ctx context.Context, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPostgresRecordsAReplayedMovementOnce(t *testing.T) {
	ctx, pool, run := ledgerPool(t)
	repo := NewLedgerRepository(pool)
	movement, entry, err := domain.PostMoneyEvent(domain.MoneyEvent{
		EventID: "evt-" + run, Kind: domain.KindCollection, Method: "PREPAID", OrderID: "O-" + run, AmountVND: 660000, OccurredAt: time.Now().UTC(),
	}, "integration")
	if err != nil {
		t.Fatal(err)
	}
	before := balanceOf(t, ctx, repo, "1120")
	for range 2 {
		if err := repo.RecordMovement(ctx, movement, entry); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, ctx, pool, `SELECT COUNT(*) FROM ledger.payment_movements WHERE order_id = $1`, "O-"+run); n != 1 {
		t.Fatalf("movements = %d", n)
	}
	if n := count(t, ctx, pool, `SELECT COUNT(*) FROM ledger.journal_entries WHERE reference_id = $1`, "O-"+run); n != 1 {
		t.Fatalf("entries = %d", n)
	}
	if got := balanceOf(t, ctx, repo, "1120") - before; got != 660000 {
		t.Fatalf("account 1120 moved by %d", got)
	}
}

type postgresBooks struct {
	ctx     context.Context
	pool    *pgxpool.Pool
	run     string
	ledger  *LedgerRepository
	cases   *CaseRepository
	batches *SettlementRepository
}

func newPostgresBooks(t *testing.T) postgresBooks {
	t.Helper()
	ctx, pool, run := ledgerPool(t)
	return postgresBooks{ctx: ctx, pool: pool, run: run, ledger: NewLedgerRepository(pool), cases: NewCaseRepository(pool), batches: NewSettlementRepository(pool)}
}

func (b postgresBooks) collect(t *testing.T, name string, amountVND int64, at time.Time) (string, string) {
	t.Helper()
	orderID := name + "-" + b.run
	movement, entry, err := domain.PostMoneyEvent(domain.MoneyEvent{
		EventID: "evt-" + orderID, Kind: domain.KindCollection, Method: "PREPAID", OrderID: orderID, AmountVND: amountVND, OccurredAt: at,
	}, "integration")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.ledger.RecordMovement(b.ctx, movement, entry); err != nil {
		t.Fatal(err)
	}
	return orderID, movement.MovementID
}

func (b postgresBooks) importStatement(t *testing.T, at time.Time, rows ...string) string {
	t.Helper()
	csv := "transaction_ref,order_id,type,gross_amount_vnd,fee_amount_vnd,net_amount_vnd,transacted_at\n"
	for _, row := range rows {
		csv += row + "," + at.Format(time.RFC3339) + "\n"
	}
	batch, lines, err := domain.ParseSettlementCSV(strings.NewReader(csv), "s.csv", "", "integration", domain.ChannelGateway)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.batches.ImportSettlementBatch(b.ctx, batch, lines); err != nil {
		t.Fatal(err)
	}
	return batch.BatchID
}

func (b postgresBooks) match(batchID string) (domain.BatchMatchSummary, error) {
	return b.batches.MatchBatch(b.ctx, batchID, b.ledger, b.cases, "integration")
}

func TestPostgresMatchesTheShortPayoutOnce(t *testing.T) {
	b := newPostgresBooks(t)
	at := time.Date(2030, 1, 10, 5, 0, 0, 0, time.UTC)
	orderID, _ := b.collect(t, "O-SC11", 660000, at)
	before := balanceOf(t, b.ctx, b.ledger, "1388")
	batchID := b.importStatement(t, at, "TX-"+b.run+","+orderID+",COLLECTION,660000,6600,650000")

	summary, err := b.match(batchID)
	if err != nil {
		t.Fatal(err)
	}
	cases, err := b.cases.ListCases(b.ctx, CaseFilter{BatchID: batchID})
	if err != nil || len(cases) != 1 || cases[0].Kind != domain.CaseAmountMismatch || cases[0].DiscrepancyVND != 3400 || cases[0].MovementID == "" {
		t.Fatalf("cases = %+v, %v", cases, err)
	}
	if summary.TotalDiscrepancyVND != 3400 || balanceOf(t, b.ctx, b.ledger, "1388")-before != 3400 {
		t.Fatalf("summary = %+v", summary)
	}
	if _, err := b.match(batchID); !errors.Is(err, ErrBatchAlreadyMatched) {
		t.Fatalf("second match = %v", err)
	}
}

func TestPostgresTwoStatementsCannotSettleOneMovement(t *testing.T) {
	b := newPostgresBooks(t)
	at := time.Date(2030, 2, 10, 5, 0, 0, 0, time.UTC)
	orderID, _ := b.collect(t, "O-RACE", 100000, at)
	batchIDs := []string{
		b.importStatement(t, at, "TX1-"+b.run+","+orderID+",COLLECTION,100000,1000,99000"),
		b.importStatement(t, at, "TX2-"+b.run+","+orderID+",COLLECTION,100000,1000,99000"),
	}
	var wg sync.WaitGroup
	summaries := make([]domain.BatchMatchSummary, len(batchIDs))
	for i, batchID := range batchIDs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			summary, err := b.match(batchID)
			if err != nil {
				t.Error(err)
			}
			summaries[i] = summary
		}()
	}
	wg.Wait()
	if summaries[0].MatchedLines+summaries[1].MatchedLines != 1 || summaries[0].DiscrepancyLines+summaries[1].DiscrepancyLines != 1 {
		t.Fatalf("summaries = %+v", summaries)
	}
	if n := count(t, b.ctx, b.pool, `SELECT COUNT(*) FROM ledger.reconciliation_cases WHERE order_id = $1 AND kind = 'DUPLICATE'`, orderID); n != 1 {
		t.Fatalf("duplicate cases = %d", n)
	}
}

func TestPostgresALaterStatementClosesAMissingCase(t *testing.T) {
	b := newPostgresBooks(t)
	at := time.Date(2030, 3, 10, 5, 0, 0, 0, time.UTC)
	present, _ := b.collect(t, "O-PRESENT", 100000, at)
	absent, absentMovement := b.collect(t, "O-ABSENT", 200000, at)
	if _, err := b.match(b.importStatement(t, at, "TXP-"+b.run+","+present+",COLLECTION,100000,1000,99000")); err != nil {
		t.Fatal(err)
	}
	caseID := "case_missing_" + absentMovement
	missing, err := b.cases.GetCase(b.ctx, caseID)
	if err != nil || missing.Status != "OPEN" || missing.Kind != domain.CaseMissing {
		t.Fatalf("missing = %+v, %v", missing, err)
	}
	later := b.importStatement(t, at, "TXA-"+b.run+","+absent+",COLLECTION,200000,2000,198000")
	if _, err := b.match(later); err != nil {
		t.Fatal(err)
	}
	closed, err := b.cases.GetCase(b.ctx, caseID)
	if err != nil || closed.Status != "RESOLVED" || closed.ResolvedBy != "SYSTEM" || !strings.Contains(closed.ResolutionNotes, later) {
		t.Fatalf("closed = %+v, %v", closed, err)
	}
	if n := count(t, b.ctx, b.pool, `SELECT COUNT(*) FROM ledger.journal_entries WHERE reference_id = $1`, caseID); n != 0 {
		t.Fatalf("entries for the case = %d", n)
	}
}

func (b postgresBooks) propose(t *testing.T, caseID string, writeOff bool) {
	t.Helper()
	request := domain.ProposeResolutionRequest{CauseCategory: "OTHER", ResolutionNotes: "checked", EvidenceReference: "TICKET-1", WriteOff: writeOff}
	if _, err := b.cases.ProposeCase(b.ctx, caseID, request, "maker"); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresASecondPersonApproves(t *testing.T) {
	b := newPostgresBooks(t)
	at := time.Date(2030, 4, 10, 5, 0, 0, 0, time.UTC)
	orderID, _ := b.collect(t, "O-APPROVE", 660000, at)
	batchID := b.importStatement(t, at, "TXR-"+b.run+","+orderID+",COLLECTION,660000,6600,650000")
	if _, err := b.match(batchID); err != nil {
		t.Fatal(err)
	}
	caseID := "case_" + batchID + "_1"
	due := time.Date(2030, 5, 1, 0, 0, 0, 0, time.UTC)
	if _, err := b.cases.AssignCase(b.ctx, caseID, "fin-owner", due); err != nil {
		t.Fatal(err)
	}
	b.propose(t, caseID, false)
	before := balanceOf(t, b.ctx, b.ledger, "1388")
	if _, _, err := b.cases.ApproveCase(b.ctx, caseID, "maker", b.ledger, b.batches); !errors.Is(err, domain.ErrSelfApproval) {
		t.Fatalf("self approval = %v", err)
	}
	if _, err := b.cases.RejectCase(b.ctx, caseID, "explain more", "checker"); err != nil {
		t.Fatal(err)
	}
	b.propose(t, caseID, false)
	approved, entry, err := b.cases.ApproveCase(b.ctx, caseID, "checker", b.ledger, b.batches)
	if err != nil || approved.Status != domain.CaseStatusResolved {
		t.Fatalf("approve = %+v, %v", approved, err)
	}
	stored, err := b.cases.GetCase(b.ctx, caseID)
	if err != nil || stored.ProposedBy != "maker" || stored.ResolvedBy != "checker" || stored.EvidenceReference != "TICKET-1" || stored.ProposedAt == nil || stored.CompensatingAccount != "6410" ||
		stored.AssignedTo != "fin-owner" || stored.ActionDueAt == nil || !stored.ActionDueAt.Equal(due) {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
	if before-balanceOf(t, b.ctx, b.ledger, "1388") != 3400 || entry.EventType != "DISCREPANCY_RESOLVED" {
		t.Fatalf("entry = %+v", entry)
	}
	if n := count(t, b.ctx, b.pool, `SELECT COUNT(*) FROM ledger.settlement_lines WHERE batch_id = $1 AND match_status = 'RESOLVED'`, batchID); n != 1 {
		t.Fatalf("resolved lines = %d", n)
	}
}

func TestPostgresAMatchAndAWriteOffCannotBothTakeOneMovement(t *testing.T) {
	b := newPostgresBooks(t)
	for round := range 10 {
		at := time.Date(2031, 1, 1+round, 5, 0, 0, 0, time.UTC)
		present, _ := b.collect(t, fmt.Sprintf("O-P%d", round), 100000, at)
		absent, movementID := b.collect(t, fmt.Sprintf("O-W%d", round), 200000, at)
		if _, err := b.match(b.importStatement(t, at, fmt.Sprintf("TXP%d-%s,%s,COLLECTION,100000,1000,99000", round, b.run, present))); err != nil {
			t.Fatal(err)
		}
		caseID := "case_missing_" + movementID
		b.propose(t, caseID, true)
		later := b.importStatement(t, at, fmt.Sprintf("TXL%d-%s,%s,COLLECTION,200000,2000,198000", round, b.run, absent))
		var wg sync.WaitGroup
		var matchErr, approveErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, matchErr = b.match(later)
		}()
		go func() {
			defer wg.Done()
			_, _, approveErr = b.cases.ApproveCase(b.ctx, caseID, "checker", b.ledger, b.batches)
		}()
		wg.Wait()
		if matchErr != nil || (approveErr != nil && !errors.Is(approveErr, domain.ErrCaseState)) {
			t.Fatalf("round %d: match %v, approve %v", round, matchErr, approveErr)
		}
		settled := count(t, b.ctx, b.pool, `SELECT COUNT(*) FROM ledger.payment_movements WHERE movement_id = $1 AND matched_batch_id <> ''`, movementID)
		writtenOff := count(t, b.ctx, b.pool, `SELECT COUNT(*) FROM ledger.payment_movements WHERE movement_id = $1 AND written_off_case_id <> ''`, movementID)
		if settled+writtenOff != 1 || (writtenOff == 1) != (approveErr == nil) {
			t.Fatalf("round %d: settled %d, written off %d, approve %v", round, settled, writtenOff, approveErr)
		}
	}
}

func TestPostgresConcurrentMatchesFinishOnASmallPool(t *testing.T) {
	b := newPostgresBooks(t)
	at := time.Date(2030, 5, 10, 5, 0, 0, 0, time.UTC)
	batchIDs := make([]string, 4)
	for i := range batchIDs {
		day := at.AddDate(0, 0, i)
		orderID, _ := b.collect(t, fmt.Sprintf("O-POOL%d", i), 100000, day)
		batchIDs[i] = b.importStatement(t, day, fmt.Sprintf("TXS%d-%s,%s,COLLECTION,100000,1000,99000", i, b.run, orderID))
	}
	config, err := pgxpool.ParseConfig(os.Getenv("DATABASE_URL_LEDGER"))
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns = 2
	ctx, cancel := context.WithTimeout(b.ctx, 20*time.Second)
	defer cancel()
	small, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer small.Close()
	ledger, cases, batches := NewLedgerRepository(small), NewCaseRepository(small), NewSettlementRepository(small)
	var wg sync.WaitGroup
	for _, batchID := range batchIDs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := batches.MatchBatch(ctx, batchID, ledger, cases, "integration"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
}
