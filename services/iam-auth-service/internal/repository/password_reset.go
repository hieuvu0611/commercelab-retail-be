package repository

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/password"
	"github.com/jackc/pgx/v5"
)

const PasswordResetLifetime = 30 * time.Minute

var ErrResetTokenInvalid = errors.New("the password reset link is invalid or has expired")

type ResetRequest struct {
	UserID string
	Email  string
	Token  string
}

func resetTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (r *UserRepository) StartPasswordReset(ctx context.Context, email string, now time.Time) (ResetRequest, error) {
	u, err := r.FindByEmail(ctx, email)
	if err != nil {
		return ResetRequest{}, err
	}
	if !u.IsActive || u.DeletedAt != nil {
		return ResetRequest{}, ErrUserNotFound
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return ResetRequest{}, fmt.Errorf("reset token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return ResetRequest{}, dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `DELETE FROM password_reset_tokens WHERE user_id = $1`, u.ID); err != nil {
		return ResetRequest{}, dependency.Wrap(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO password_reset_tokens (token_hash, user_id, expires_at) VALUES ($1, $2, $3)`,
		resetTokenHash(token), u.ID, now.UTC().Add(PasswordResetLifetime)); err != nil {
		return ResetRequest{}, dependency.Wrap(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return ResetRequest{}, dependency.Wrap(err)
	}
	return ResetRequest{UserID: u.ID, Email: u.Email, Token: token}, nil
}

const usableResetToken = `
	SELECT u.id, u.email FROM password_reset_tokens t JOIN users u ON u.id = t.user_id
	WHERE t.token_hash = $1 AND t.used_at IS NULL AND t.expires_at > $2 AND u.is_active AND u.deleted_at IS NULL`

func (r *UserRepository) PasswordResetAccount(ctx context.Context, token string, now time.Time) (userID, email string, err error) {
	err = r.pool.QueryRow(ctx, usableResetToken, resetTokenHash(token), now.UTC()).Scan(&userID, &email)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrResetTokenInvalid
	}
	return userID, email, dependency.Wrap(err)
}

func (r *UserRepository) CompletePasswordReset(ctx context.Context, token, newPassword string, now time.Time) (string, error) {
	hash, err := password.Hash(newPassword)
	if err != nil {
		return "", err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return "", dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var userID, email string
	err = tx.QueryRow(ctx, usableResetToken+` FOR UPDATE OF t, u`, resetTokenHash(token), now.UTC()).Scan(&userID, &email)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrResetTokenInvalid
	}
	if err != nil {
		return "", dependency.Wrap(err)
	}
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE users SET password_hash = $2, must_change_password = FALSE WHERE id = $1`, []any{userID, hash}},
		{`UPDATE refresh_tokens SET revoked_at = $2 WHERE user_id = $1 AND revoked_at IS NULL`, []any{userID, now.UTC()}},
		{`UPDATE password_reset_tokens SET used_at = $2 WHERE user_id = $1 AND used_at IS NULL`, []any{userID, now.UTC()}},
	} {
		if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
			return "", dependency.Wrap(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", dependency.Wrap(err)
	}
	return userID, nil
}
