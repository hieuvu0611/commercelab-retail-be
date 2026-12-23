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

type demoUser struct {
	id, email, fullName, role, warehouseScope string
	grant                                     RoleGrant
}

var demoUsers = []demoUser{
	{"user-lan", "lan@example.com", "Khách hàng Lan", "CUSTOMER", "NONE", RoleGrant{Role: "CUSTOMER"}},
	{"staff-wh-hcm", "wh.hcm@commercelab.vn", "Nhân viên Kho HCM", "WAREHOUSE_STAFF", "WH-HCM-01", RoleGrant{Role: "WAREHOUSE_STAFF", WarehouseID: "WH-HCM-01"}},
	{"staff-wh-hn", "wh.hn@commercelab.vn", "Nhân viên Kho HN", "WAREHOUSE_STAFF", "WH-HN-01", RoleGrant{Role: "WAREHOUSE_STAFF", WarehouseID: "WH-HN-01"}},
	{"staff-cskh", "cskh@commercelab.vn", "Chuyên viên CSKH", "CSKH", "ALL", RoleGrant{Role: "SUPPORT_AGENT"}},
	{"staff-finance", "finance@commercelab.vn", "Kế toán Đối soát", "FINANCE", "ALL", RoleGrant{Role: "FINANCE"}},
	{"mgr-ops", "ops.mgr@commercelab.vn", "Quản lý Vận hành", "OPS_MGR", "ALL", RoleGrant{Role: "OPS_MGR"}},
	{"staff-admin", "admin@commercelab.vn", "Access Administrator", "ACCESS_ADMIN", "ALL", RoleGrant{Role: "ACCESS_ADMIN"}},
	{"staff-product", "product@commercelab.vn", "Product Staff", "PRODUCT_STAFF", "ALL", RoleGrant{Role: "PRODUCT_STAFF"}},
	{"staff-marketing", "marketing@commercelab.vn", "Marketing Staff", "MARKETING", "ALL", RoleGrant{Role: "MARKETING"}},
	{"staff-whm-hcm", "whmgr.hcm@commercelab.vn", "Warehouse Manager HCM", "WAREHOUSE_MGR", "WH-HCM-01", RoleGrant{Role: "WAREHOUSE_MGR", WarehouseID: "WH-HCM-01"}},
	{"staff-whm-all", "whmgr.all@commercelab.vn", "Warehouse Manager All", "WAREHOUSE_MGR", "ALL", RoleGrant{Role: "WAREHOUSE_MGR"}},
	{"staff-delivery-coord", "delivery.coord@commercelab.vn", "Delivery Coordinator", "DELIVERY_COORD", "ALL", RoleGrant{Role: "DELIVERY_COORD"}},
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
	tx, err := r.users.pool.Begin(ctx)
	if err != nil {
		return 0, dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	ids := make([]string, 0, len(demoUsers))
	for _, user := range demoUsers {
		ids = append(ids, user.id)
		tag, err := tx.Exec(ctx, `
			INSERT INTO users (id, email, full_name, password_hash, role, warehouse_scope, is_active)
			VALUES ($1, $2, $3, $4, $5, $6, TRUE)
			ON CONFLICT DO NOTHING
		`, user.id, user.email, user.fullName, hash, user.role, user.warehouseScope)
		if err != nil {
			return 0, dependency.Wrap(err)
		}
		if tag.RowsAffected() == 0 {
			continue
		}
		if err := insertGrants(ctx, tx, user.id, []RoleGrant{user.grant}); err != nil {
			return 0, err
		}
	}
	tag, err := tx.Exec(ctx, `
		UPDATE users SET password_hash = $1, is_active = TRUE
		WHERE id = ANY($2) AND deleted_at IS NULL
	`, hash, ids)
	if err != nil {
		return 0, dependency.Wrap(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, dependency.Wrap(err)
	}
	return tag.RowsAffected(), nil
}
