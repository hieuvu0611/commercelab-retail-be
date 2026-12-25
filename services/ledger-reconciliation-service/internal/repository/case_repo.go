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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const systemActor = "SYSTEM"

var (
	ErrCaseNotFound = errors.New("reconciliation case not found")
)

type CaseFilter struct {
	Status  string
	BatchID string
	OrderID string
}

type CaseRepository struct {
	pool *pgxpool.Pool

	mu    sync.Mutex
	cases map[string]*domain.ReconciliationCase
}

func NewCaseRepository(pool *pgxpool.Pool) *CaseRepository {
	return &CaseRepository{
		pool:  pool,
		cases: make(map[string]*domain.ReconciliationCase),
	}
}

type caseExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func createCaseWith(ctx context.Context, exec caseExecer, c domain.ReconciliationCase) (bool, error) {
	tag, err := exec.Exec(ctx, `
		INSERT INTO ledger.reconciliation_cases (
			case_id, batch_id, line_number, order_id, transaction_ref,
			expected_payout_vnd, actual_payout_vnd, discrepancy_vnd,
			cause_category, status, assigned_to, created_at, updated_at, kind, movement_id
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
		ON CONFLICT (case_id) DO NOTHING
	`,
		c.CaseID, c.BatchID, c.LineNumber, c.OrderID, c.TransactionRef,
		c.ExpectedPayoutVND, c.ActualPayoutVND, c.DiscrepancyVND,
		c.CauseCategory, c.Status, c.AssignedTo, c.CreatedAt, c.UpdatedAt, c.Kind, c.MovementID,
	)
	if err != nil {
		return false, dependency.Wrap(err)
	}
	return tag.RowsAffected() == 1, nil
}

// CreateCase persists a new reconciliation case (or ignores if already exists)
func (r *CaseRepository) CreateCase(ctx context.Context, c domain.ReconciliationCase) error {
	if r.pool == nil {
		r.insert(c)
		return nil
	}

	_, err := createCaseWith(ctx, r.pool, c)
	return err
}

func (r *CaseRepository) insert(c domain.ReconciliationCase) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.cases[c.CaseID]; exists {
		return false
	}
	cp := c
	r.cases[c.CaseID] = &cp
	return true
}

func (r *CaseRepository) resolveMissing(movementID, notes string, at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.cases {
		if c.MovementID != movementID || c.Kind != domain.CaseMissing || c.Status == "RESOLVED" {
			continue
		}
		resolved := *c
		resolved.Status, resolved.ResolvedBy, resolved.ResolutionNotes = "RESOLVED", systemActor, notes
		resolved.ResolvedAt, resolved.UpdatedAt = &at, at
		r.cases[resolved.CaseID] = &resolved
	}
}

// ListCases returns cases matching filter, sorted by created_at DESC
func (r *CaseRepository) ListCases(ctx context.Context, filter CaseFilter) ([]domain.ReconciliationCase, error) {
	if r.pool == nil {
		r.mu.Lock()
		defer r.mu.Unlock()

		res := make([]domain.ReconciliationCase, 0, len(r.cases))
		for _, c := range r.cases {
			if filter.Status != "" && c.Status != filter.Status {
				continue
			}
			if filter.BatchID != "" && c.BatchID != filter.BatchID {
				continue
			}
			if filter.OrderID != "" && c.OrderID != filter.OrderID {
				continue
			}
			res = append(res, *c)
		}
		sort.Slice(res, func(i, j int) bool {
			return res[i].CreatedAt.After(res[j].CreatedAt)
		})
		return res, nil
	}

	query := `
		SELECT
			case_id, batch_id, line_number, order_id, transaction_ref,
			expected_payout_vnd, actual_payout_vnd, discrepancy_vnd,
			cause_category, status, assigned_to, resolved_by, resolution_notes,
			resolved_at, created_at, updated_at, kind, movement_id,
			proposed_by, proposed_at, evidence_reference, compensating_account, write_off, rejection_notes, action_due_at
		FROM ledger.reconciliation_cases
		WHERE 1=1
	`
	args := []any{}
	idx := 1
	if filter.Status != "" {
		query += fmt.Sprintf(" AND status = $%d", idx)
		args = append(args, filter.Status)
		idx++
	}
	if filter.BatchID != "" {
		query += fmt.Sprintf(" AND batch_id = $%d", idx)
		args = append(args, filter.BatchID)
		idx++
	}
	if filter.OrderID != "" {
		query += fmt.Sprintf(" AND order_id = $%d", idx)
		args = append(args, filter.OrderID)
		idx++
	}
	query += " ORDER BY created_at DESC"

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, dependency.Wrap(err)
	}
	defer rows.Close()

	res := make([]domain.ReconciliationCase, 0)
	for rows.Next() {
		var c domain.ReconciliationCase
		var resolvedAt *time.Time
		err := rows.Scan(
			&c.CaseID, &c.BatchID, &c.LineNumber, &c.OrderID, &c.TransactionRef,
			&c.ExpectedPayoutVND, &c.ActualPayoutVND, &c.DiscrepancyVND,
			&c.CauseCategory, &c.Status, &c.AssignedTo, &c.ResolvedBy, &c.ResolutionNotes,
			&resolvedAt, &c.CreatedAt, &c.UpdatedAt, &c.Kind, &c.MovementID,
			&c.ProposedBy, &c.ProposedAt, &c.EvidenceReference, &c.CompensatingAccount, &c.WriteOff, &c.RejectionNotes, &c.ActionDueAt,
		)
		if err != nil {
			return nil, dependency.Wrap(err)
		}
		c.ResolvedAt = resolvedAt
		res = append(res, c)
	}
	return res, rows.Err()
}

// GetCase retrieves a single reconciliation case by ID
func (r *CaseRepository) GetCase(ctx context.Context, caseID string) (domain.ReconciliationCase, error) {
	if r.pool == nil {
		r.mu.Lock()
		defer r.mu.Unlock()

		c, exists := r.cases[caseID]
		if !exists {
			return domain.ReconciliationCase{}, ErrCaseNotFound
		}
		return *c, nil
	}

	return getCaseWith(ctx, r.pool, caseID, false)
}

func getCaseWith(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, caseID string, lock bool) (domain.ReconciliationCase, error) {
	var c domain.ReconciliationCase
	var resolvedAt *time.Time
	query := `
		SELECT
			case_id, batch_id, line_number, order_id, transaction_ref,
			expected_payout_vnd, actual_payout_vnd, discrepancy_vnd,
			cause_category, status, assigned_to, resolved_by, resolution_notes,
			resolved_at, created_at, updated_at, kind, movement_id,
			proposed_by, proposed_at, evidence_reference, compensating_account, write_off, rejection_notes, action_due_at
		FROM ledger.reconciliation_cases
		WHERE case_id = $1
	`
	if lock {
		query += " FOR UPDATE"
	}
	err := db.QueryRow(ctx, query, caseID).Scan(
		&c.CaseID, &c.BatchID, &c.LineNumber, &c.OrderID, &c.TransactionRef,
		&c.ExpectedPayoutVND, &c.ActualPayoutVND, &c.DiscrepancyVND,
		&c.CauseCategory, &c.Status, &c.AssignedTo, &c.ResolvedBy, &c.ResolutionNotes,
		&resolvedAt, &c.CreatedAt, &c.UpdatedAt, &c.Kind, &c.MovementID,
		&c.ProposedBy, &c.ProposedAt, &c.EvidenceReference, &c.CompensatingAccount, &c.WriteOff, &c.RejectionNotes, &c.ActionDueAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ReconciliationCase{}, ErrCaseNotFound
		}
		return domain.ReconciliationCase{}, dependency.Wrap(err)
	}
	c.ResolvedAt = resolvedAt
	return c, nil
}

func (r *CaseRepository) ProposeCase(ctx context.Context, caseID string, req domain.ProposeResolutionRequest, actor string) (domain.ReconciliationCase, error) {
	return r.change(ctx, caseID, func(c domain.ReconciliationCase) (domain.ReconciliationCase, error) {
		return domain.Propose(c, req, actor, time.Now().UTC())
	})
}

func (r *CaseRepository) RejectCase(ctx context.Context, caseID, notes, actor string) (domain.ReconciliationCase, error) {
	return r.change(ctx, caseID, func(c domain.ReconciliationCase) (domain.ReconciliationCase, error) {
		return domain.Reject(c, notes, actor, time.Now().UTC())
	})
}

func (r *CaseRepository) AssignCase(ctx context.Context, caseID, owner string, dueAt time.Time) (domain.ReconciliationCase, error) {
	return r.change(ctx, caseID, func(c domain.ReconciliationCase) (domain.ReconciliationCase, error) {
		return domain.Assign(c, owner, dueAt, time.Now().UTC())
	})
}

func (r *CaseRepository) change(
	ctx context.Context,
	caseID string,
	apply func(domain.ReconciliationCase) (domain.ReconciliationCase, error),
) (domain.ReconciliationCase, error) {
	if r.pool == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		current, found := r.cases[caseID]
		if !found {
			return domain.ReconciliationCase{}, ErrCaseNotFound
		}
		next, err := apply(*current)
		if err != nil {
			return domain.ReconciliationCase{}, err
		}
		r.cases[caseID] = &next
		return next, nil
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.ReconciliationCase{}, dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	current, err := getCaseWith(ctx, tx, caseID, true)
	if err != nil {
		return domain.ReconciliationCase{}, err
	}
	next, err := apply(current)
	if err != nil {
		return domain.ReconciliationCase{}, err
	}
	if err := saveCase(ctx, tx, next); err != nil {
		return domain.ReconciliationCase{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.ReconciliationCase{}, dependency.Wrap(err)
	}
	return next, nil
}

func saveCase(ctx context.Context, tx pgx.Tx, c domain.ReconciliationCase) error {
	_, err := tx.Exec(ctx, `
		UPDATE ledger.reconciliation_cases
		SET status = $2, cause_category = $3, resolution_notes = $4, resolved_by = $5, resolved_at = $6, updated_at = $7,
			proposed_by = $8, proposed_at = $9, evidence_reference = $10, compensating_account = $11, write_off = $12,
			rejection_notes = $13, assigned_to = $14, action_due_at = $15
		WHERE case_id = $1
	`, c.CaseID, c.Status, c.CauseCategory, c.ResolutionNotes, c.ResolvedBy, c.ResolvedAt, c.UpdatedAt,
		c.ProposedBy, c.ProposedAt, c.EvidenceReference, c.CompensatingAccount, c.WriteOff, c.RejectionNotes,
		c.AssignedTo, c.ActionDueAt)
	return dependency.Wrap(err)
}

func (r *CaseRepository) ApproveCase(
	ctx context.Context,
	caseID, actor string,
	ledgerRepo *LedgerRepository,
	settleRepo *SettlementRepository,
) (domain.ReconciliationCase, domain.JournalEntry, error) {
	if r.pool == nil {
		return r.approveInMemory(ctx, caseID, actor, ledgerRepo, settleRepo)
	}
	fail := func(err error) (domain.ReconciliationCase, domain.JournalEntry, error) {
		return domain.ReconciliationCase{}, domain.JournalEntry{}, err
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fail(dependency.Wrap(err))
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockMatching(ctx, tx); err != nil {
		return fail(err)
	}
	current, err := getCaseWith(ctx, tx, caseID, true)
	if err != nil {
		return fail(err)
	}
	movement, err := lockMovement(ctx, tx, current.MovementID)
	if err != nil {
		return fail(err)
	}
	next, entry, err := domain.Approve(current, movement, actor, time.Now().UTC())
	if err != nil {
		return fail(err)
	}
	if err := recordJournalEntryTx(ctx, tx, *entry); err != nil {
		return fail(err)
	}
	if next.WriteOff {
		if _, err := tx.Exec(ctx, `UPDATE ledger.payment_movements SET written_off_case_id = $2 WHERE movement_id = $1`, next.MovementID, caseID); err != nil {
			return fail(dependency.Wrap(err))
		}
	}
	if next.LineNumber > 0 {
		tag, err := tx.Exec(ctx, `UPDATE ledger.settlement_lines SET match_status = 'RESOLVED'
			WHERE batch_id = $1 AND line_number = $2`, next.BatchID, next.LineNumber)
		if err != nil {
			return fail(dependency.Wrap(err))
		}
		if tag.RowsAffected() != 1 {
			return fail(fmt.Errorf("settlement line %s/%d not found", next.BatchID, next.LineNumber))
		}
	}
	if err := saveCase(ctx, tx, next); err != nil {
		return fail(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fail(dependency.Wrap(err))
	}
	return next, *entry, nil
}

func (r *CaseRepository) approveInMemory(
	ctx context.Context,
	caseID, actor string,
	ledgerRepo *LedgerRepository,
	settleRepo *SettlementRepository,
) (domain.ReconciliationCase, domain.JournalEntry, error) {
	fail := func(err error) (domain.ReconciliationCase, domain.JournalEntry, error) {
		return domain.ReconciliationCase{}, domain.JournalEntry{}, err
	}
	ledgerRepo.matchMu.Lock()
	defer ledgerRepo.matchMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()

	current, found := r.cases[caseID]
	if !found {
		return fail(ErrCaseNotFound)
	}
	var movement *domain.Movement
	if m, ok := ledgerRepo.Movement(current.MovementID); ok {
		movement = &m
	}
	next, entry, err := domain.Approve(*current, movement, actor, time.Now().UTC())
	if err != nil {
		return fail(err)
	}
	if _, err := ledgerRepo.RecordJournalEntry(ctx, *entry); err != nil {
		return fail(err)
	}
	if next.WriteOff {
		ledgerRepo.writeOff(next.MovementID, caseID)
	}
	if next.LineNumber > 0 {
		if err := settleRepo.UpdateLineMatchStatus(ctx, next.BatchID, next.LineNumber, domain.CaseStatusResolved); err != nil {
			return fail(err)
		}
	}
	r.cases[caseID] = &next
	return next, *entry, nil
}
