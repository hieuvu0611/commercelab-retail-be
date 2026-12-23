package repository

import (
	"context"
	"encoding/json"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/jackc/pgx/v5/pgxpool"
)

type AuditRecord struct {
	ID           int64
	Event        string
	ActorUserID  string
	TargetUserID string
	Outcome      string
	Reason       string
	Detail       map[string]any
	At           time.Time
}

type AuditFilter struct {
	ActorID string
	Event   string
	From    *time.Time
	To      *time.Time
	Limit   int
	Offset  int
}

type AuditRepository struct {
	pool *pgxpool.Pool
}

func NewAuditRepository(pool *pgxpool.Pool) *AuditRepository {
	return &AuditRepository{pool: pool}
}

const auditWhere = `
	FROM auth_audit_logs
	WHERE ($1::text = '' OR actor_user_id = $1::text OR target_user_id = $1::text)
	  AND ($2::text = '' OR event = $2::text)
	  AND ($3::timestamptz IS NULL OR at >= $3::timestamptz)
	  AND ($4::timestamptz IS NULL OR at < $4::timestamptz)`

func (r *AuditRepository) ListAuditRecords(ctx context.Context, f AuditFilter) ([]AuditRecord, int, error) {
	filters := []any{f.ActorID, f.Event, f.From, f.To}
	var total int
	if err := r.pool.QueryRow(ctx, `SELECT count(*)`+auditWhere, filters...).Scan(&total); err != nil {
		return nil, 0, dependency.Wrap(err)
	}
	rows, err := r.pool.Query(ctx, `
		SELECT id, event, COALESCE(actor_user_id, ''), COALESCE(target_user_id, ''), outcome, COALESCE(reason, ''), detail, at`+
		auditWhere+`
		ORDER BY at DESC, id DESC
		LIMIT $5 OFFSET $6`, append(filters, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, dependency.Wrap(err)
	}
	defer rows.Close()
	var records []AuditRecord
	for rows.Next() {
		var record AuditRecord
		var detail []byte
		if err := rows.Scan(&record.ID, &record.Event, &record.ActorUserID, &record.TargetUserID, &record.Outcome,
			&record.Reason, &detail, &record.At); err != nil {
			return nil, 0, dependency.Wrap(err)
		}
		if err := json.Unmarshal(detail, &record.Detail); err != nil {
			return nil, 0, err
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, dependency.Wrap(err)
	}
	return records, total, nil
}
