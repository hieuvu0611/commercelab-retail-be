package repository

import (
	"context"
	"errors"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type StaffDirectoryRepository struct {
	pool *pgxpool.Pool
}

func NewStaffDirectory(pool *pgxpool.Pool) *StaffDirectoryRepository {
	return &StaffDirectoryRepository{pool: pool}
}

func (r *StaffDirectoryRepository) ActiveUserIDsByRole(ctx context.Context, role string) ([]string, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT DISTINCT u.id FROM users u JOIN user_roles r ON r.user_id = u.id
		WHERE r.role = $1 AND u.is_active AND u.deleted_at IS NULL
		ORDER BY u.id
	`, role)
	if err != nil {
		return nil, dependency.Wrap(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	return ids, dependency.Wrap(err)
}

func (r *StaffDirectoryRepository) ActiveEmail(ctx context.Context, userID string) (string, error) {
	var email string
	err := r.pool.QueryRow(ctx, `SELECT email FROM users WHERE id = $1 AND is_active AND deleted_at IS NULL`, userID).Scan(&email)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrUserNotFound
	}
	return email, dependency.Wrap(err)
}
