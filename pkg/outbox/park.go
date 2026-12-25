package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kerr"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/telemetry"
)

var tables = []string{IAMTable, OrdersTable, PaymentsTable, "inventory.outbox_events", "fulfillment.outbox_events"}

func knownTable(table string) bool { return slices.Contains(tables, table) }

func isRowFailure(err error) bool {
	return errors.Is(err, kerr.MessageTooLarge) || errors.Is(err, kerr.InvalidRecord) || errors.Is(err, kerr.InvalidTopicException)
}

func ReplayParked(ctx context.Context, pool *pgxpool.Pool, table, eventID string) (int64, error) {
	if !knownTable(table) {
		return 0, fmt.Errorf("unknown outbox table %q", table)
	}
	tag, err := pool.Exec(ctx, `UPDATE `+table+` SET status = 'PENDING', last_error = NULL
		WHERE status = 'PARKED' AND ($1 = '' OR event_id = $1)`, eventID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func registerTableMetrics(pool *pgxpool.Pool, table string) {
	telemetry.DefaultRegistry().RegisterCollector(func(ctx context.Context) []telemetry.GaugeSample {
		var parked, pending int64
		var oldestSeconds float64
		err := pool.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM `+table+` WHERE status = 'PARKED'), COUNT(*),
			COALESCE(EXTRACT(EPOCH FROM (NOW() - MIN(created_at))), 0)::float8 FROM `+table+` WHERE status = 'PENDING'`).Scan(&parked, &pending, &oldestSeconds)
		if err != nil {
			return nil
		}
		labels := map[string]string{"table": table}
		return []telemetry.GaugeSample{
			{Name: "commercelab_outbox_parked_rows", Help: "Outbox rows that cannot be published and wait for a replay.", Labels: labels, Value: float64(parked)},
			{Name: "commercelab_outbox_pending_rows", Help: "Outbox rows waiting to be published.", Labels: labels, Value: float64(pending)},
			{Name: "commercelab_outbox_oldest_unpublished_seconds", Help: "Age of the oldest unpublished outbox row.", Labels: labels, Value: oldestSeconds},
		}
	})
}
