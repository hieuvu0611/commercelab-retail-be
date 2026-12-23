package repository

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	GrantRequestPending  = "PENDING"
	GrantRequestApproved = "APPROVED"
	GrantRequestRejected = "REJECTED"
	GrantRequestClosed   = "CLOSED"
)

var (
	ErrApprovalRequired      = errors.New("the role grant needs approval by a second person")
	ErrNoApprover            = errors.New("nobody else can approve this role grant")
	ErrRequestAlreadyPending = errors.New("a role request is already waiting for this user")
	ErrRequestNotFound       = errors.New("role request not found")
	ErrRequestNotPending     = errors.New("role request is already closed")
	ErrOwnRequest            = errors.New("the requester and the affected user cannot decide a role request")
)

var sensitiveRoles = map[string]bool{
	"ACCESS_ADMIN": true, "OPS_MGR": true, "FINANCE_MGR": true, "FINANCE": true, "SUPPORT_LEAD": true, "WAREHOUSE_MGR": true,
}

var approverRoles = map[string]bool{"ACCESS_ADMIN": true, "OPS_MGR": true}

type PendingApprovalError struct{ RequestID string }

func (e *PendingApprovalError) Error() string { return ErrApprovalRequired.Error() }

func (e *PendingApprovalError) Unwrap() error { return ErrApprovalRequired }

type GrantRequest struct {
	ID            string
	Action        string
	TargetUserID  string
	TargetName    string
	TargetEmail   string
	Grants        []RoleGrant
	Reason        string
	MakerUserID   string
	MakerName     string
	CheckerUserID string
	DecisionNote  string
	Status        string
	CreatedAt     time.Time
	DecidedAt     *time.Time
}

type storedGrant struct {
	Role        string `json:"role"`
	WarehouseID string `json:"warehouseId,omitempty"`
}

func splitSensitiveAdditions(before, after []RoleGrant) (immediate, sensitive []RoleGrant) {
	for _, g := range after {
		if sensitiveRoles[g.Role] && !slices.Contains(before, g) {
			sensitive = append(sensitive, g)
		} else {
			immediate = append(immediate, g)
		}
	}
	return immediate, sensitive
}

func (r *AdminRepository) decideGrants(ctx context.Context, tx pgx.Tx, actorID, targetID string, before, after []RoleGrant, reason string) (applied, pending []RoleGrant, err error) {
	immediate, sensitive := splitSensitiveAdditions(before, after)
	if len(sensitive) == 0 {
		return after, nil, nil
	}
	approverExists, err := otherApproverExists(ctx, tx, actorID, targetID)
	if err != nil {
		return nil, nil, err
	}
	if !approverExists && slices.ContainsFunc(sensitive, func(g RoleGrant) bool { return !approverRoles[g.Role] }) {
		return nil, nil, ErrNoApprover
	}
	marker, err := tx.Exec(ctx, `INSERT INTO approver_bootstrap (id) VALUES (1) ON CONFLICT (id) DO NOTHING`)
	if err != nil {
		return nil, nil, dependency.Wrap(err)
	}
	if approverExists {
		return immediate, sensitive, nil
	}
	if marker.RowsAffected() == 0 {
		return nil, nil, ErrNoApprover
	}
	if err := r.audit(ctx, tx, "ADMIN_ROLES_CHANGED_NO_APPROVER", actorID, targetID, reason,
		map[string]any{"grants": grantNames(sensitive)}); err != nil {
		return nil, nil, err
	}
	return after, nil, nil
}

func otherApproverExists(ctx context.Context, tx pgx.Tx, actorID, targetID string) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM users u JOIN user_roles ur ON ur.user_id = u.id
			WHERE u.is_active AND u.deleted_at IS NULL AND u.id <> $1 AND u.id <> $2 AND ur.role IN ('ACCESS_ADMIN', 'OPS_MGR')
		)
	`, actorID, targetID).Scan(&exists)
	return exists, dependency.Wrap(err)
}

type newGrantRequest struct {
	action       string
	makerID      string
	targetID     string
	grants       []RoleGrant
	reason       string
	passwordHash string
}

func insertGrantRequest(ctx context.Context, q queryer, in newGrantRequest) (string, error) {
	requestID, err := NewTokenID("rgr-")
	if err != nil {
		return "", err
	}
	stored := make([]storedGrant, 0, len(in.grants))
	for _, g := range in.grants {
		stored = append(stored, storedGrant(g))
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		return "", err
	}
	_, err = q.Exec(ctx, `
		INSERT INTO role_grant_requests (request_id, target_user_id, grants, reason, maker_user_id, action, password_hash)
		VALUES ($1, $2, $3::jsonb, $4, $5, $6, NULLIF($7, ''))
	`, requestID, in.targetID, string(raw), in.reason, in.makerID, in.action, in.passwordHash)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "uq_grant_request_pending" {
		return "", ErrRequestAlreadyPending
	}
	if err != nil {
		return "", dependency.Wrap(err)
	}
	return requestID, nil
}

func closePendingRequests(ctx context.Context, q queryer, targetID string) error {
	_, err := q.Exec(ctx, `
		UPDATE role_grant_requests SET status = $2, decided_at = NOW(), password_hash = NULL WHERE target_user_id = $1 AND status = $3
	`, targetID, GrantRequestClosed, GrantRequestPending)
	return dependency.Wrap(err)
}

const selectGrantRequest = `
	SELECT r.request_id, r.target_user_id, t.full_name, t.email, r.grants, r.reason, r.maker_user_id,
	       COALESCE(m.full_name, ''), COALESCE(r.checker_user_id, ''), r.decision_note, r.status, r.created_at, r.decided_at, r.action
	FROM role_grant_requests r
	JOIN users t ON t.id = r.target_user_id
	LEFT JOIN users m ON m.id = r.maker_user_id`

func scanGrantRequest(row pgx.Row) (GrantRequest, error) {
	var req GrantRequest
	var raw []byte
	if err := row.Scan(&req.ID, &req.TargetUserID, &req.TargetName, &req.TargetEmail, &raw, &req.Reason, &req.MakerUserID,
		&req.MakerName, &req.CheckerUserID, &req.DecisionNote, &req.Status, &req.CreatedAt, &req.DecidedAt, &req.Action); err != nil {
		return GrantRequest{}, err
	}
	var stored []storedGrant
	if err := json.Unmarshal(raw, &stored); err != nil {
		return GrantRequest{}, err
	}
	for _, g := range stored {
		req.Grants = append(req.Grants, RoleGrant(g))
	}
	return req, nil
}

func (r *AdminRepository) ListGrantRequests(ctx context.Context, status string) ([]GrantRequest, error) {
	rows, err := r.users.pool.Query(ctx, selectGrantRequest+` WHERE r.status = $1 ORDER BY r.created_at, r.request_id`, status)
	if err != nil {
		return nil, dependency.Wrap(err)
	}
	defer rows.Close()
	requests := make([]GrantRequest, 0)
	for rows.Next() {
		req, err := scanGrantRequest(rows)
		if err != nil {
			return nil, dependency.Wrap(err)
		}
		requests = append(requests, req)
	}
	return requests, dependency.Wrap(rows.Err())
}

func (r *AdminRepository) approveGrants(ctx context.Context, tx pgx.Tx, actorID string, req GrantRequest) error {
	current, err := r.users.loadGrants(ctx, req.TargetUserID)
	if err != nil {
		return err
	}
	next := slices.Clone(current)
	for _, g := range req.Grants {
		if !slices.Contains(next, g) {
			next = append(next, g)
		}
	}
	return r.applyGrants(ctx, tx, actorID, req.TargetUserID, next, req.Reason)
}

func (r *AdminRepository) DecideGrantRequest(ctx context.Context, actorID, requestID string, approve bool, note string) (GrantRequest, error) {
	tx, err := r.users.pool.Begin(ctx)
	if err != nil {
		return GrantRequest{}, dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM users WHERE id = (SELECT target_user_id FROM role_grant_requests WHERE request_id = $1) FOR UPDATE
	`, requestID); err != nil {
		return GrantRequest{}, dependency.Wrap(err)
	}
	req, err := scanGrantRequest(tx.QueryRow(ctx, selectGrantRequest+` WHERE r.request_id = $1 FOR UPDATE OF r`, requestID))
	if errors.Is(err, pgx.ErrNoRows) {
		return GrantRequest{}, ErrRequestNotFound
	}
	if err != nil {
		return GrantRequest{}, dependency.Wrap(err)
	}
	if actorID == req.MakerUserID || actorID == req.TargetUserID {
		return GrantRequest{}, ErrOwnRequest
	}
	if req.Status != GrantRequestPending {
		return GrantRequest{}, ErrRequestNotPending
	}

	status, event := GrantRequestRejected, "ADMIN_ROLE_REQUEST_REJECTED"
	if approve {
		status, event = GrantRequestApproved, "ADMIN_ROLE_REQUEST_APPROVED"
		apply := r.approveStaffPassword
		if req.Action == RequestActionGrant {
			apply = r.approveGrants
		}
		if err := apply(ctx, tx, actorID, req); err != nil {
			return GrantRequest{}, err
		}
	}
	decidedAt := r.now().UTC()
	if _, err := tx.Exec(ctx, `
		UPDATE role_grant_requests SET status = $2, checker_user_id = $3, decision_note = $4, decided_at = $5, password_hash = NULL WHERE request_id = $1
	`, requestID, status, actorID, note, decidedAt); err != nil {
		return GrantRequest{}, dependency.Wrap(err)
	}
	if err := r.audit(ctx, tx, event, actorID, req.TargetUserID, req.Reason,
		map[string]any{"requestId": requestID, "requestedBy": req.MakerUserID, "action": req.Action, "grants": grantNames(req.Grants), "note": note}); err != nil {
		return GrantRequest{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return GrantRequest{}, dependency.Wrap(err)
	}
	req.Status, req.CheckerUserID, req.DecisionNote, req.DecidedAt = status, actorID, note, &decidedAt
	return req, nil
}
