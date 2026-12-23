package repository

import (
	"context"
	"errors"
	"slices"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/password"
	"github.com/jackc/pgx/v5"
)

const (
	RequestActionGrant         = "GRANT"
	RequestActionPasswordReset = "PASSWORD_RESET"
	RequestActionReactivate    = "REACTIVATE"
)

var (
	ErrNotStaffAccount = errors.New("the account is not a staff account")
	ErrAccountInactive = errors.New("the account is deactivated")
	ErrAccountActive   = errors.New("the account is already active")
)

func passwordAction(reactivate bool) string {
	if reactivate {
		return RequestActionReactivate
	}
	return RequestActionPasswordReset
}

func (r *AdminRepository) lockStaffAccount(ctx context.Context, tx pgx.Tx, targetID string, reactivate bool) ([]RoleGrant, error) {
	var isActive, erased bool
	err := tx.QueryRow(ctx, `SELECT is_active, deleted_at IS NOT NULL FROM users WHERE id = $1 FOR UPDATE`, targetID).Scan(&isActive, &erased)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, dependency.Wrap(err)
	}
	if erased {
		return nil, ErrAccountDeleted
	}
	grants, err := r.users.loadGrants(ctx, targetID)
	if err != nil {
		return nil, err
	}
	switch {
	case !slices.ContainsFunc(grants, func(g RoleGrant) bool { return g.Role != "CUSTOMER" }):
		return nil, ErrNotStaffAccount
	case reactivate && isActive:
		return nil, ErrAccountActive
	case !reactivate && !isActive:
		return nil, ErrAccountInactive
	}
	return grants, nil
}

func (r *AdminRepository) applyStaffPassword(ctx context.Context, tx pgx.Tx, actorID, targetID, hash, reason string, reactivate bool) error {
	if _, err := tx.Exec(ctx, `
		UPDATE users SET password_hash = $2, must_change_password = TRUE, is_active = TRUE WHERE id = $1
	`, targetID, hash); err != nil {
		return dependency.Wrap(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE refresh_tokens SET revoked_at = $2 WHERE user_id = $1 AND revoked_at IS NULL`, targetID, r.now().UTC()); err != nil {
		return dependency.Wrap(err)
	}
	event := "ADMIN_PASSWORD_RESET"
	if reactivate {
		event = "ADMIN_USER_REACTIVATED"
	}
	return r.audit(ctx, tx, event, actorID, targetID, reason, map[string]any{})
}

func (r *AdminRepository) ResetStaffPassword(ctx context.Context, actorID, targetID, newPassword, reason string, reactivate bool) (User, error) {
	if actorID == targetID {
		return User{}, ErrSelfModification
	}
	tx, err := r.users.pool.Begin(ctx)
	if err != nil {
		return User{}, dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	grants, err := r.lockStaffAccount(ctx, tx, targetID, reactivate)
	if err != nil {
		return User{}, err
	}
	hash, err := password.Hash(newPassword)
	if err != nil {
		return User{}, err
	}
	var requestID string
	if slices.ContainsFunc(grants, func(g RoleGrant) bool { return sensitiveRoles[g.Role] }) {
		exists, err := otherApproverExists(ctx, tx, actorID, targetID)
		if err != nil {
			return User{}, err
		}
		if !exists {
			return User{}, ErrNoApprover
		}
		requestID, err = insertGrantRequest(ctx, tx, newGrantRequest{
			action: passwordAction(reactivate), makerID: actorID, targetID: targetID, reason: reason, passwordHash: hash,
		})
		if err != nil {
			return User{}, err
		}
		if err := r.audit(ctx, tx, "ADMIN_PASSWORD_RESET_REQUESTED", actorID, targetID, reason,
			map[string]any{"requestId": requestID, "action": passwordAction(reactivate)}); err != nil {
			return User{}, err
		}
	} else if err := r.applyStaffPassword(ctx, tx, actorID, targetID, hash, reason, reactivate); err != nil {
		return User{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return User{}, dependency.Wrap(err)
	}
	if requestID != "" {
		return User{}, &PendingApprovalError{RequestID: requestID}
	}
	return r.users.FindByID(ctx, targetID)
}

func (r *AdminRepository) approveStaffPassword(ctx context.Context, tx pgx.Tx, actorID string, req GrantRequest) error {
	reactivate := req.Action == RequestActionReactivate
	if _, err := r.lockStaffAccount(ctx, tx, req.TargetUserID, reactivate); err != nil {
		return err
	}
	var hash string
	if err := tx.QueryRow(ctx, `SELECT password_hash FROM role_grant_requests WHERE request_id = $1`, req.ID).Scan(&hash); err != nil {
		return dependency.Wrap(err)
	}
	return r.applyStaffPassword(ctx, tx, actorID, req.TargetUserID, hash, req.Reason, reactivate)
}

var ErrTemporaryPasswordGone = errors.New("the temporary password was already replaced")

func (r *UserRepository) ReplaceTemporaryPassword(ctx context.Context, userID, temporaryHash, newPassword string) error {
	hash, err := password.Hash(newPassword)
	if err != nil {
		return err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `
		UPDATE users SET password_hash = $3, must_change_password = FALSE
		WHERE id = $1 AND password_hash = $2 AND must_change_password AND is_active AND deleted_at IS NULL
	`, userID, temporaryHash, hash)
	if err != nil {
		return dependency.Wrap(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrTemporaryPasswordGone
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO auth_audit_logs (event, actor_user_id, target_user_id, outcome, at)
		VALUES ('PASSWORD_CHANGED', $1, $1, 'SUCCESS', NOW())
	`, userID); err != nil {
		return dependency.Wrap(err)
	}
	return dependency.Wrap(tx.Commit(ctx))
}
