package refundwatch

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Store interface {
	Due(ctx context.Context, orderID string, at time.Time) error
	Settle(ctx context.Context, orderID string, at time.Time) error
	Overdue(ctx context.Context, now time.Time) ([]string, error)
}

type watched struct {
	dueAt   time.Time
	settled bool
}

type MemoryStore struct {
	mu   sync.Mutex
	rows map[string]watched
}

func NewMemoryStore() *MemoryStore { return &MemoryStore{rows: map[string]watched{}} }

func (s *MemoryStore) Due(_ context.Context, orderID string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.rows[orderID]; !exists {
		s.rows[orderID] = watched{dueAt: at}
	}
	return nil
}

func (s *MemoryStore) Settle(_ context.Context, orderID string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.rows[orderID]
	row.settled = true
	s.rows[orderID] = row
	return nil
}

func (s *MemoryStore) Overdue(_ context.Context, now time.Time) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for id, row := range s.rows {
		if !row.settled && row.dueAt.Before(now) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

type PostgresStore struct{ pool *pgxpool.Pool }

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore { return &PostgresStore{pool: pool} }

func (s *PostgresStore) Due(ctx context.Context, orderID string, at time.Time) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO notifications.refund_watch (order_id, due_at) VALUES ($1, $2) ON CONFLICT (order_id) DO NOTHING`, orderID, at)
	return dependency.Wrap(err)
}

func (s *PostgresStore) Settle(ctx context.Context, orderID string, at time.Time) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO notifications.refund_watch (order_id, settled_at) VALUES ($1, $2)
		ON CONFLICT (order_id) DO UPDATE SET settled_at = EXCLUDED.settled_at
	`, orderID, at)
	return dependency.Wrap(err)
}

func (s *PostgresStore) Overdue(ctx context.Context, now time.Time) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT order_id FROM notifications.refund_watch WHERE settled_at IS NULL AND due_at < $1 ORDER BY order_id`, now)
	if err != nil {
		return nil, dependency.Wrap(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	return ids, dependency.Wrap(err)
}
