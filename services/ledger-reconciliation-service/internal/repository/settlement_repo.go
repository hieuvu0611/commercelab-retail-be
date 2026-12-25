package repository

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrBatchNotFound       = errors.New("settlement batch not found")
	ErrBatchAlreadyMatched = errors.New("the settlement batch was already matched")
)

const batchImported = "IMPORTED"

type SettlementRepository struct {
	pool *pgxpool.Pool

	// In-memory fallback
	mu      sync.Mutex
	batches map[string]*domain.SettlementBatch
	lines   map[string][]domain.SettlementLine // keyed by batchID
	byHash  map[string]string                  // hash -> batchID
}

func NewSettlementRepository(pool *pgxpool.Pool) *SettlementRepository {
	return &SettlementRepository{
		pool:    pool,
		batches: make(map[string]*domain.SettlementBatch),
		lines:   make(map[string][]domain.SettlementLine),
		byHash:  make(map[string]string),
	}
}

// ImportSettlementBatch stores a settlement batch and its lines idempotently.
// If the file hash was already imported, it returns (existingBatch, true, nil) with 0 duplicate rows written.
func (r *SettlementRepository) ImportSettlementBatch(
	ctx context.Context,
	batch domain.SettlementBatch,
	lines []domain.SettlementLine,
) (domain.SettlementBatch, bool, error) {
	if r.pool == nil {
		r.mu.Lock()
		defer r.mu.Unlock()

		// Idempotency check by file hash
		if existingID, exists := r.byHash[batch.FileHash]; exists {
			if existing, ok := r.batches[existingID]; ok {
				return *existing, true, nil
			}
		}

		cpBatch := batch
		r.batches[batch.BatchID] = &cpBatch
		r.byHash[batch.FileHash] = batch.BatchID

		cpLines := make([]domain.SettlementLine, len(lines))
		copy(cpLines, lines)
		r.lines[batch.BatchID] = cpLines

		return batch, false, nil
	}

	// 1. Check if hash exists in PostgreSQL
	var existing domain.SettlementBatch
	err := r.pool.QueryRow(ctx, `
		SELECT batch_id, filename, s3_key, file_hash, total_rows, total_gross_vnd, total_fee_vnd, total_net_vnd, status, imported_by, imported_at, created_at, source
		FROM settlement_batches WHERE file_hash = $1
	`, batch.FileHash).Scan(
		&existing.BatchID, &existing.Filename, &existing.S3Key, &existing.FileHash,
		&existing.TotalRows, &existing.TotalGrossVND, &existing.TotalFeeVND, &existing.TotalNetVND,
		&existing.Status, &existing.ImportedBy, &existing.ImportedAt, &existing.CreatedAt, &existing.Source,
	)
	if err == nil {
		// Already imported! Return existing batch without writing duplicates
		return existing, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.SettlementBatch{}, false, dependency.Wrap(err)
	}

	// 2. Insert new batch and lines inside transaction
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.SettlementBatch{}, false, dependency.Wrap(err)
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, `
		INSERT INTO settlement_batches (
			batch_id, filename, s3_key, file_hash, total_rows, total_gross_vnd, total_fee_vnd, total_net_vnd, status, imported_by, imported_at, created_at, source
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
	`, batch.BatchID, batch.Filename, batch.S3Key, batch.FileHash, batch.TotalRows, batch.TotalGrossVND, batch.TotalFeeVND, batch.TotalNetVND, batch.Status, batch.ImportedBy, batch.ImportedAt, batch.CreatedAt, batch.Source)
	if err != nil {
		return domain.SettlementBatch{}, false, dependency.Wrap(err)
	}

	for _, l := range lines {
		_, err = tx.Exec(ctx, `
			INSERT INTO settlement_lines (
				batch_id, line_number, transaction_ref, order_id, type, gross_amount_vnd, fee_amount_vnd, net_amount_vnd, transacted_at, match_status, created_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		`, batch.BatchID, l.LineNumber, l.TransactionRef, l.OrderID, l.Type, l.GrossAmountVND, l.FeeAmountVND, l.NetAmountVND, l.TransactedAt, l.MatchStatus, l.CreatedAt)
		if err != nil {
			return domain.SettlementBatch{}, false, dependency.Wrap(err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.SettlementBatch{}, false, dependency.Wrap(err)
	}

	return batch, false, nil
}

type settlementQuerier interface {
	movementQuerier
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// GetSettlementBatch retrieves a batch by ID
func (r *SettlementRepository) GetSettlementBatch(ctx context.Context, batchID string) (domain.SettlementBatch, error) {
	if r.pool == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		b, ok := r.batches[batchID]
		if !ok {
			return domain.SettlementBatch{}, ErrBatchNotFound
		}
		return *b, nil
	}

	return batchWith(ctx, r.pool, batchID)
}

func batchWith(ctx context.Context, db settlementQuerier, batchID string) (domain.SettlementBatch, error) {
	var b domain.SettlementBatch
	err := db.QueryRow(ctx, `
		SELECT batch_id, filename, s3_key, file_hash, total_rows, total_gross_vnd, total_fee_vnd, total_net_vnd, status, imported_by, imported_at, created_at, source
		FROM settlement_batches WHERE batch_id = $1
	`, batchID).Scan(
		&b.BatchID, &b.Filename, &b.S3Key, &b.FileHash,
		&b.TotalRows, &b.TotalGrossVND, &b.TotalFeeVND, &b.TotalNetVND,
		&b.Status, &b.ImportedBy, &b.ImportedAt, &b.CreatedAt, &b.Source,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.SettlementBatch{}, ErrBatchNotFound
		}
		return domain.SettlementBatch{}, dependency.Wrap(err)
	}
	return b, nil
}

// ListSettlementBatches returns batches sorted newest first
func (r *SettlementRepository) ListSettlementBatches(ctx context.Context, limit, offset int) ([]domain.SettlementBatch, int, error) {
	if limit <= 0 {
		limit = 50
	}

	if r.pool == nil {
		r.mu.Lock()
		defer r.mu.Unlock()

		list := make([]domain.SettlementBatch, 0, len(r.batches))
		for _, b := range r.batches {
			list = append(list, *b)
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].ImportedAt.Equal(list[j].ImportedAt) {
				return list[i].BatchID > list[j].BatchID
			}
			return list[i].ImportedAt.After(list[j].ImportedAt)
		})

		total := len(list)
		if offset >= total {
			return []domain.SettlementBatch{}, total, nil
		}
		end := offset + limit
		if end > total {
			end = total
		}
		return list[offset:end], total, nil
	}

	var total int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM settlement_batches`).Scan(&total); err != nil {
		return nil, 0, dependency.Wrap(err)
	}

	rows, err := r.pool.Query(ctx, `
		SELECT batch_id, filename, s3_key, file_hash, total_rows, total_gross_vnd, total_fee_vnd, total_net_vnd, status, imported_by, imported_at, created_at, source
		FROM settlement_batches
		ORDER BY imported_at DESC, batch_id DESC
		LIMIT $1 OFFSET $2
	`, limit, offset)
	if err != nil {
		return nil, 0, dependency.Wrap(err)
	}
	defer rows.Close()

	list := make([]domain.SettlementBatch, 0)
	for rows.Next() {
		var b domain.SettlementBatch
		if err := rows.Scan(
			&b.BatchID, &b.Filename, &b.S3Key, &b.FileHash,
			&b.TotalRows, &b.TotalGrossVND, &b.TotalFeeVND, &b.TotalNetVND,
			&b.Status, &b.ImportedBy, &b.ImportedAt, &b.CreatedAt, &b.Source,
		); err != nil {
			return nil, 0, dependency.Wrap(err)
		}
		list = append(list, b)
	}
	return list, total, nil
}

// ListSettlementLines returns all lines for a batch
func (r *SettlementRepository) ListSettlementLines(ctx context.Context, batchID string) ([]domain.SettlementLine, error) {
	if r.pool == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		lines, ok := r.lines[batchID]
		if !ok {
			return []domain.SettlementLine{}, nil
		}
		cp := make([]domain.SettlementLine, len(lines))
		copy(cp, lines)
		return cp, nil
	}

	return linesWith(ctx, r.pool, batchID)
}

func linesWith(ctx context.Context, db settlementQuerier, batchID string) ([]domain.SettlementLine, error) {
	rows, err := db.Query(ctx, `
		SELECT line_id, batch_id, line_number, transaction_ref, order_id, type, gross_amount_vnd, fee_amount_vnd, net_amount_vnd, transacted_at, match_status, created_at
		FROM settlement_lines
		WHERE batch_id = $1
		ORDER BY line_number ASC
	`, batchID)
	if err != nil {
		return nil, dependency.Wrap(err)
	}
	defer rows.Close()

	lines := make([]domain.SettlementLine, 0)
	for rows.Next() {
		var l domain.SettlementLine
		if err := rows.Scan(
			&l.LineID, &l.BatchID, &l.LineNumber, &l.TransactionRef, &l.OrderID, &l.Type,
			&l.GrossAmountVND, &l.FeeAmountVND, &l.NetAmountVND, &l.TransactedAt, &l.MatchStatus, &l.CreatedAt,
		); err != nil {
			return nil, dependency.Wrap(err)
		}
		lines = append(lines, l)
	}
	return lines, nil
}

// UpdateLineMatchStatus updates the matching status of a line
func (r *SettlementRepository) UpdateLineMatchStatus(ctx context.Context, batchID string, lineNumber int, status string) error {
	if r.pool == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		lines := r.lines[batchID]
		for i := range lines {
			if lines[i].LineNumber == lineNumber && lines[i].MatchStatus != "RESOLVED" {
				lines[i].MatchStatus = status
				return nil
			}
		}
		return nil
	}

	_, err := r.pool.Exec(ctx, `
		UPDATE settlement_lines SET match_status = $3
		WHERE batch_id = $1 AND line_number = $2 AND match_status <> 'RESOLVED'
	`, batchID, lineNumber, status)
	if err != nil {
		return dependency.Wrap(err)
	}
	return nil
}

// UpdateBatchStatus updates the status of a settlement batch
func (r *SettlementRepository) UpdateBatchStatus(ctx context.Context, batchID string, status string) error {
	if r.pool == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		if b, ok := r.batches[batchID]; ok {
			b.Status = status
		}
		return nil
	}

	_, err := r.pool.Exec(ctx, `UPDATE settlement_batches SET status = $2 WHERE batch_id = $1`, batchID, status)
	if err != nil {
		return dependency.Wrap(err)
	}
	return nil
}

func (r *SettlementRepository) MatchBatch(
	ctx context.Context,
	batchID string,
	ledgerRepo *LedgerRepository,
	caseRepo *CaseRepository,
	actor string,
) (domain.BatchMatchSummary, error) {
	if r.pool == nil {
		return r.matchInMemory(ctx, batchID, ledgerRepo, caseRepo, actor)
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.BatchMatchSummary{}, dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockMatching(ctx, tx); err != nil {
		return domain.BatchMatchSummary{}, err
	}
	batch, err := batchWith(ctx, tx, batchID)
	if err != nil {
		return domain.BatchMatchSummary{}, err
	}
	lines, err := linesWith(ctx, tx, batchID)
	if err != nil {
		return domain.BatchMatchSummary{}, err
	}
	if err := checkMatchable(batch, lines); err != nil {
		return domain.BatchMatchSummary{}, err
	}
	from, to := domain.StatementPeriod(lines)
	movements, err := queryMovements(ctx, tx, true, batch.Source, orderIDs(lines), from, to)
	if err != nil {
		return domain.BatchMatchSummary{}, err
	}
	plan, err := domain.MatchLines(batch.BatchID, batch.Source, lines, movements, actor)
	if err != nil {
		return domain.BatchMatchSummary{}, err
	}
	summary, err := applyMatchPlan(ctx, txMatchWriter{tx: tx}, batch.BatchID, plan)
	if err != nil {
		return domain.BatchMatchSummary{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.BatchMatchSummary{}, dependency.Wrap(err)
	}
	return summary, nil
}

const matchingTimeLimit = "2min"

func lockMatching(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `SELECT set_config('statement_timeout', $1, true), set_config('lock_timeout', $1, true)`, matchingTimeLimit); err != nil {
		return dependency.Wrap(err)
	}
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('ledger.match'))`)
	return dependency.Wrap(err)
}

func (r *SettlementRepository) matchInMemory(ctx context.Context, batchID string, ledgerRepo *LedgerRepository, caseRepo *CaseRepository, actor string) (domain.BatchMatchSummary, error) {
	ledgerRepo.matchMu.Lock()
	defer ledgerRepo.matchMu.Unlock()

	batch, err := r.GetSettlementBatch(ctx, batchID)
	if err != nil {
		return domain.BatchMatchSummary{}, err
	}
	lines, err := r.ListSettlementLines(ctx, batchID)
	if err != nil {
		return domain.BatchMatchSummary{}, err
	}
	if err := checkMatchable(batch, lines); err != nil {
		return domain.BatchMatchSummary{}, err
	}
	from, to := domain.StatementPeriod(lines)
	movements, err := ledgerRepo.MovementsForMatching(ctx, batch.Source, orderIDs(lines), from, to)
	if err != nil {
		return domain.BatchMatchSummary{}, err
	}
	plan, err := domain.MatchLines(batch.BatchID, batch.Source, lines, movements, actor)
	if err != nil {
		return domain.BatchMatchSummary{}, err
	}
	return applyMatchPlan(ctx, memoryMatchWriter{ledger: ledgerRepo, cases: caseRepo, settlements: r}, batch.BatchID, plan)
}

func checkMatchable(batch domain.SettlementBatch, lines []domain.SettlementLine) error {
	if batch.Status != batchImported {
		return ErrBatchAlreadyMatched
	}
	for _, line := range lines {
		if err := domain.ValidateSettlementLine(line, batch.Source); err != nil {
			return err
		}
	}
	return nil
}

func orderIDs(lines []domain.SettlementLine) []string {
	ids := make([]string, len(lines))
	for i, line := range lines {
		ids[i] = line.OrderID
	}
	return ids
}

type matchWriter interface {
	recordEntry(ctx context.Context, entry domain.JournalEntry) error
	claimMovement(ctx context.Context, movementID, batchID string, lineNumber int) error
	createCase(ctx context.Context, c domain.ReconciliationCase) (bool, error)
	setLineStatus(ctx context.Context, batchID string, lineNumber int, status string) error
	resolveMissing(ctx context.Context, movementID, notes string, at time.Time) error
	setBatchStatus(ctx context.Context, batchID, status string) error
}

func applyMatchPlan(ctx context.Context, w matchWriter, batchID string, plan domain.MatchPlan) (domain.BatchMatchSummary, error) {
	now := time.Now().UTC()
	summary := domain.BatchMatchSummary{BatchID: batchID, TotalLines: len(plan.Lines), Results: make([]domain.MatchResult, 0, len(plan.Lines))}
	casesCreated := 0
	openCase := func(c domain.ReconciliationCase) error {
		c.BatchID, c.CauseCategory, c.Status, c.CreatedAt, c.UpdatedAt = batchID, "UNCLASSIFIED", "OPEN", now, now
		created, err := w.createCase(ctx, c)
		if created {
			casesCreated++
		}
		return err
	}

	for _, outcome := range plan.Lines {
		line, result := outcome.Line, outcome.Result
		if err := w.recordEntry(ctx, outcome.Entry); err != nil {
			return domain.BatchMatchSummary{}, err
		}
		summary.JournalEntriesCreated++
		if outcome.MovementID != "" {
			if err := w.claimMovement(ctx, outcome.MovementID, batchID, line.LineNumber); err != nil {
				return domain.BatchMatchSummary{}, err
			}
			notes := fmt.Sprintf("Settled by statement %s line %d", batchID, line.LineNumber)
			if err := w.resolveMissing(ctx, outcome.MovementID, notes, now); err != nil {
				return domain.BatchMatchSummary{}, err
			}
		}
		if outcome.Kind == "" {
			summary.MatchedLines++
		} else {
			summary.DiscrepancyLines++
			if err := openCase(domain.ReconciliationCase{
				CaseID: fmt.Sprintf("case_%s_%d", batchID, line.LineNumber), LineNumber: line.LineNumber,
				OrderID: line.OrderID, TransactionRef: line.TransactionRef, Kind: outcome.Kind, MovementID: outcome.MovementID,
				ExpectedPayoutVND: result.ExpectedPayoutVND, ActualPayoutVND: result.ActualPayoutVND, DiscrepancyVND: result.DiscrepancyVND,
			}); err != nil {
				return domain.BatchMatchSummary{}, err
			}
		}
		if err := w.setLineStatus(ctx, batchID, line.LineNumber, result.Status); err != nil {
			return domain.BatchMatchSummary{}, err
		}
		sign := int64(1)
		if line.Type == string(domain.KindRefund) {
			sign = -1
		}
		summary.TotalGrossVND += sign * line.GrossAmountVND
		summary.TotalNetVND += sign * line.NetAmountVND
		summary.TotalFeeVND += result.CalculatedFeeVND
		summary.TotalDiscrepancyVND += result.DiscrepancyVND
		summary.Results = append(summary.Results, result)
	}

	for _, m := range plan.Missing {
		amount := m.AmountVND
		if m.Kind == domain.KindRefund {
			amount = -amount
		}
		if err := openCase(domain.ReconciliationCase{
			CaseID: "case_missing_" + m.MovementID, OrderID: m.OrderID, Kind: domain.CaseMissing, MovementID: m.MovementID,
			ExpectedPayoutVND: amount, DiscrepancyVND: amount,
		}); err != nil {
			return domain.BatchMatchSummary{}, err
		}
	}

	summary.BatchStatus = "RECONCILED"
	if casesCreated > 0 {
		summary.BatchStatus = "PARTIALLY_RECONCILED"
	}
	if err := w.setBatchStatus(ctx, batchID, summary.BatchStatus); err != nil {
		return domain.BatchMatchSummary{}, err
	}
	return summary, nil
}

type txMatchWriter struct{ tx pgx.Tx }

func (w txMatchWriter) recordEntry(ctx context.Context, entry domain.JournalEntry) error {
	if err := domain.ValidateJournalEntry(entry); err != nil {
		return err
	}
	return recordJournalEntryTx(ctx, w.tx, entry)
}

func (w txMatchWriter) claimMovement(ctx context.Context, movementID, batchID string, lineNumber int) error {
	tag, err := w.tx.Exec(ctx, `UPDATE ledger.payment_movements SET matched_batch_id = $2, matched_line_number = $3
		WHERE movement_id = $1 AND matched_batch_id = '' AND written_off_case_id = ''`, movementID, batchID, lineNumber)
	if err != nil {
		return dependency.Wrap(err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("%w: %s", ErrMovementNotOpen, movementID)
	}
	return nil
}

func (w txMatchWriter) createCase(ctx context.Context, c domain.ReconciliationCase) (bool, error) {
	return createCaseWith(ctx, w.tx, c)
}

func (w txMatchWriter) setLineStatus(ctx context.Context, batchID string, lineNumber int, status string) error {
	_, err := w.tx.Exec(ctx, `UPDATE ledger.settlement_lines SET match_status = $3
		WHERE batch_id = $1 AND line_number = $2 AND match_status <> 'RESOLVED'`, batchID, lineNumber, status)
	return dependency.Wrap(err)
}

func (w txMatchWriter) resolveMissing(ctx context.Context, movementID, notes string, at time.Time) error {
	_, err := w.tx.Exec(ctx, `UPDATE ledger.reconciliation_cases
		SET status = 'RESOLVED', resolved_by = $2, resolution_notes = $3, resolved_at = $4, updated_at = $4
		WHERE movement_id = $1 AND kind = 'MISSING' AND status <> 'RESOLVED'`, movementID, systemActor, notes, at)
	return dependency.Wrap(err)
}

func (w txMatchWriter) setBatchStatus(ctx context.Context, batchID, status string) error {
	_, err := w.tx.Exec(ctx, `UPDATE ledger.settlement_batches SET status = $2 WHERE batch_id = $1`, batchID, status)
	return dependency.Wrap(err)
}

type memoryMatchWriter struct {
	ledger      *LedgerRepository
	cases       *CaseRepository
	settlements *SettlementRepository
}

func (w memoryMatchWriter) recordEntry(ctx context.Context, entry domain.JournalEntry) error {
	_, err := w.ledger.RecordJournalEntry(ctx, entry)
	return err
}

func (w memoryMatchWriter) claimMovement(_ context.Context, movementID, batchID string, lineNumber int) error {
	return w.ledger.claimMovement(movementID, batchID, lineNumber)
}

func (w memoryMatchWriter) createCase(_ context.Context, c domain.ReconciliationCase) (bool, error) {
	return w.cases.insert(c), nil
}

func (w memoryMatchWriter) setLineStatus(ctx context.Context, batchID string, lineNumber int, status string) error {
	return w.settlements.UpdateLineMatchStatus(ctx, batchID, lineNumber, status)
}

func (w memoryMatchWriter) resolveMissing(_ context.Context, movementID, notes string, at time.Time) error {
	w.cases.resolveMissing(movementID, notes, at)
	return nil
}

func (w memoryMatchWriter) setBatchStatus(ctx context.Context, batchID, status string) error {
	return w.settlements.UpdateBatchStatus(ctx, batchID, status)
}

// GetReconciliationOverview returns aggregate metrics across all batches and lines
func (r *SettlementRepository) GetReconciliationOverview(ctx context.Context) (domain.ReconciliationOverview, error) {
	if r.pool == nil {
		r.mu.Lock()
		defer r.mu.Unlock()

		overview := domain.ReconciliationOverview{
			TotalBatches: len(r.batches),
		}
		for _, b := range r.batches {
			if b.Status == "RECONCILED" {
				overview.ReconciledBatches++
			} else {
				overview.PendingBatches++
			}
		}
		for _, lines := range r.lines {
			overview.TotalLinesProcessed += len(lines)
			for _, l := range lines {
				if l.MatchStatus == domain.MatchStatusMatched {
					overview.MatchedLines++
				}
			}
		}
		return overview, nil
	}

	var overview domain.ReconciliationOverview
	err := r.pool.QueryRow(ctx, `
		SELECT
			COUNT(*),
			COALESCE(COUNT(*) FILTER (WHERE status = 'RECONCILED'), 0),
			COALESCE(COUNT(*) FILTER (WHERE status != 'RECONCILED'), 0)
		FROM settlement_batches
	`).Scan(&overview.TotalBatches, &overview.ReconciledBatches, &overview.PendingBatches)
	if err != nil {
		return overview, dependency.Wrap(err)
	}

	err = r.pool.QueryRow(ctx, `
		SELECT
			COUNT(*),
			COALESCE(COUNT(*) FILTER (WHERE match_status = 'MATCHED'), 0)
		FROM settlement_lines
	`).Scan(&overview.TotalLinesProcessed, &overview.MatchedLines)
	if err != nil {
		return overview, dependency.Wrap(err)
	}

	return overview, nil
}
