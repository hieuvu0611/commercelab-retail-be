package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrMFANotFound = errors.New("multi-factor authentication is not set up")

type MFARecord struct {
	SealedSecret string
	Enabled      bool
}

type MFARepository struct{ pool *pgxpool.Pool }

func NewMFARepository(pool *pgxpool.Pool) *MFARepository { return &MFARepository{pool: pool} }

func (r *MFARepository) Get(ctx context.Context, userID string) (MFARecord, error) {
	var rec MFARecord
	err := r.pool.QueryRow(ctx, `SELECT sealed_secret, enabled_at IS NOT NULL FROM user_mfa WHERE user_id = $1`, userID).
		Scan(&rec.SealedSecret, &rec.Enabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return MFARecord{}, ErrMFANotFound
	}
	if err != nil {
		return MFARecord{}, dependency.Wrap(err)
	}
	return rec, nil
}

func (r *MFARepository) Reseal(ctx context.Context, reseal func(sealed, userID string) (string, bool, error)) (int, error) {
	rows, err := r.pool.Query(ctx, `SELECT user_id, sealed_secret FROM user_mfa ORDER BY user_id`)
	if err != nil {
		return 0, dependency.Wrap(err)
	}
	type record struct{ userID, sealed string }
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record, error) {
		var rec record
		err := row.Scan(&rec.userID, &rec.sealed)
		return rec, err
	})
	if err != nil {
		return 0, dependency.Wrap(err)
	}
	updated, unreadable := 0, 0
	for _, rec := range records {
		resealed, changed, err := reseal(rec.sealed, rec.userID)
		if err != nil {
			unreadable++
			continue
		}
		if !changed {
			continue
		}
		done, err := r.changed(ctx, `UPDATE user_mfa SET sealed_secret = $3 WHERE user_id = $1 AND sealed_secret = $2`, rec.userID, rec.sealed, resealed)
		if err != nil {
			return updated, err
		}
		if !done {
			return updated, fmt.Errorf("MFA secret of user %s changed while resealing; run the command again", rec.userID)
		}
		updated++
	}
	if unreadable > 0 {
		return updated, fmt.Errorf("%d MFA secret(s) cannot be opened with the current or previous key", unreadable)
	}
	return updated, nil
}

func (r *MFARepository) SavePending(ctx context.Context, userID, sealedSecret string) (bool, error) {
	return r.changed(ctx, `
		INSERT INTO user_mfa (user_id, sealed_secret) VALUES ($1, $2)
		ON CONFLICT (user_id) DO UPDATE SET sealed_secret = EXCLUDED.sealed_secret
		WHERE user_mfa.enabled_at IS NULL
	`, userID, sealedSecret)
}

func (r *MFARepository) Activate(ctx context.Context, userID string, step int64, recoveryHashes []string) (bool, error) {
	return r.changed(ctx, `
		UPDATE user_mfa SET enabled_at = NOW(), last_step = $2, recovery_hashes = $3
		WHERE user_id = $1 AND enabled_at IS NULL
	`, userID, step, recoveryHashes)
}

func (r *MFARepository) AdvanceStep(ctx context.Context, userID string, step int64) (bool, error) {
	return r.changed(ctx, `UPDATE user_mfa SET last_step = $2 WHERE user_id = $1 AND enabled_at IS NOT NULL AND last_step < $2`, userID, step)
}

func (r *MFARepository) ConsumeRecoveryCode(ctx context.Context, userID, hash string) (bool, error) {
	return r.changed(ctx, `
		UPDATE user_mfa SET recovery_hashes = array_remove(recovery_hashes, $2)
		WHERE user_id = $1 AND enabled_at IS NOT NULL AND $2 = ANY(recovery_hashes)
	`, userID, hash)
}

func (r *MFARepository) changed(ctx context.Context, query string, args ...any) (bool, error) {
	tag, err := r.pool.Exec(ctx, query, args...)
	if err != nil {
		return false, dependency.Wrap(err)
	}
	return tag.RowsAffected() == 1, nil
}

func (r *AdminRepository) ResetMFA(ctx context.Context, actorID, targetID, reason string) error {
	if actorID == targetID {
		return ErrSelfModification
	}
	tx, err := r.users.pool.Begin(ctx)
	if err != nil {
		return dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id = $1)`, targetID).Scan(&exists); err != nil {
		return dependency.Wrap(err)
	}
	if !exists {
		return ErrUserNotFound
	}
	if _, err := tx.Exec(ctx, `DELETE FROM user_mfa WHERE user_id = $1`, targetID); err != nil {
		return dependency.Wrap(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE refresh_tokens SET revoked_at = $2 WHERE user_id = $1 AND revoked_at IS NULL`, targetID, r.now().UTC()); err != nil {
		return dependency.Wrap(err)
	}
	if err := r.audit(ctx, tx, "ADMIN_MFA_RESET", actorID, targetID, reason, map[string]any{}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return dependency.Wrap(err)
	}
	return nil
}
