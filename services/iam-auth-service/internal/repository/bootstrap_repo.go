package repository

import (
	"context"
	"errors"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/password"
	"github.com/jackc/pgx/v5"
)

const (
	publishedSHA256Hash   = "8d969eef6ecad3c29a3a629280e686cf0c3f5d5a86aff3ca12020c923adc6c92"
	publishedArgon2idHash = "$argon2id$v=19$m=19456,t=2,p=1$Y29tbWVyY2VsYWItZGV2IQ$T0z8uA0OLoGs98KpaLlVwoIuImdW9D73LWf17+VAaKk"
	bootstrapActorID      = "system:bootstrap"
	bootstrapAdminRole    = "ACCESS_ADMIN"
)

var ErrBootstrapEmailTaken = errors.New("the bootstrap email belongs to an account that is not an administrator")

var demoUserIDs = []string{
	"user-lan", "staff-wh-hcm", "staff-wh-hn", "staff-cskh", "staff-finance", "mgr-ops", "staff-admin",
	"staff-product", "staff-marketing", "staff-whm-hcm", "staff-whm-all", "staff-delivery-coord",
}

func isPublishedHash(hash string) bool {
	return hash == publishedSHA256Hash || hash == publishedArgon2idHash
}

func (r *AdminRepository) EnsureBootstrapAdmin(ctx context.Context, email, fullName, plain string) (bool, error) {
	hash, err := password.Hash(plain)
	if err != nil {
		return false, err
	}
	tx, err := r.users.pool.Begin(ctx)
	if err != nil {
		return false, dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	normalized := NormalizeEmail(email)
	var userID, currentHash string
	err = tx.QueryRow(ctx, `SELECT id, password_hash FROM users WHERE email = $1 AND deleted_at IS NULL FOR UPDATE`, normalized).Scan(&userID, &currentHash)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if userID, err = newUserID(); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO users (id, email, full_name, password_hash, role, warehouse_scope, is_active)
			VALUES ($1, $2, $3, $4, $5, 'ALL', TRUE)
		`, userID, normalized, fullName, hash, bootstrapAdminRole); err != nil {
			return false, dependency.Wrap(err)
		}
	case err != nil:
		return false, dependency.Wrap(err)
	case !isPublishedHash(currentHash):
		var isAdmin bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_roles WHERE user_id = $1 AND role = $2)`, userID, bootstrapAdminRole).Scan(&isAdmin); err != nil {
			return false, dependency.Wrap(err)
		}
		if !isAdmin {
			return false, ErrBootstrapEmailTaken
		}
		return false, nil
	default:
		if _, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2, is_active = TRUE WHERE id = $1`, userID, hash); err != nil {
			return false, dependency.Wrap(err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM user_roles WHERE user_id = $1`, userID); err != nil {
			return false, dependency.Wrap(err)
		}
	}
	if err := insertGrants(ctx, tx, userID, []RoleGrant{{Role: bootstrapAdminRole}}); err != nil {
		return false, err
	}
	if err := r.audit(ctx, tx, "BOOTSTRAP_ADMIN", bootstrapActorID, userID, "first administrator from environment", nil); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, dependency.Wrap(err)
	}
	return true, nil
}

func (r *AdminRepository) ActivateDemoUsers(ctx context.Context, plain string) (int64, error) {
	hash, err := password.Hash(plain)
	if err != nil {
		return 0, err
	}
	tag, err := r.users.pool.Exec(ctx, `
		UPDATE users SET password_hash = $1, is_active = TRUE
		WHERE id = ANY($2) AND deleted_at IS NULL
	`, hash, demoUserIDs)
	if err != nil {
		return 0, dependency.Wrap(err)
	}
	return tag.RowsAffected(), nil
}
