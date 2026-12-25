package attempt

import (
	"context"
	"errors"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/outbox"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresStore keeps attempts in payments.payment_attempts and the totals in payments.order_payment_summary.
type PostgresStore struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool, now: func() time.Time { return time.Now().UTC() }}
}

const attemptColumns = `attempt_id, order_id, user_id, idempotency_key, payment_method, amount_vnd, captured_amount_vnd, status, unknown_deadline, outcome_at, created_at`

func scanAttempt(row pgx.Row) (Attempt, error) {
	var a Attempt
	err := row.Scan(&a.AttemptID, &a.OrderID, &a.UserID, &a.IdempotencyKey, &a.PaymentMethod, &a.AmountVND, &a.CapturedAmountVND, &a.Status, &a.UnknownDeadline, &a.OutcomeAt, &a.CreatedAt)
	return a, err
}

func (s *PostgresStore) Create(ctx context.Context, a Attempt) (Attempt, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Attempt{}, false, dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// ON CONFLICT DO NOTHING covers every unique rule at once (key, attempt id, one attempt per order); a
	// concurrent duplicate waits for the first insert and then falls through to the checks below.
	status := a.Status
	if status == "" {
		if a.PaymentMethod == "COD" {
			status = StatusCODPending
		} else {
			status = StatusProcessing
		}
	}
	method := a.PaymentMethod
	if method == "" {
		method = "PREPAID"
	}
	tag, err := tx.Exec(ctx, `INSERT INTO payments.payment_attempts (attempt_id, order_id, user_id, idempotency_key, payment_method, amount_vnd, status, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT DO NOTHING`,
		a.AttemptID, a.OrderID, a.UserID, a.IdempotencyKey, method, a.AmountVND, status, s.now())
	if err != nil {
		return Attempt{}, false, dependency.Wrap(err)
	}
	if tag.RowsAffected() == 1 {
		if _, err := tx.Exec(ctx, `INSERT INTO payments.order_payment_summary (order_id, expected_amount) VALUES ($1, $2)
			ON CONFLICT (order_id) DO UPDATE SET expected_amount = EXCLUDED.expected_amount`, a.OrderID, a.AmountVND); err != nil {
			return Attempt{}, false, dependency.Wrap(err)
		}
		stored, err := scanAttempt(tx.QueryRow(ctx, `SELECT `+attemptColumns+` FROM payments.payment_attempts WHERE attempt_id = $1`, a.AttemptID))
		if err != nil {
			return Attempt{}, false, dependency.Wrap(err)
		}
		return stored, false, dependency.Wrap(tx.Commit(ctx))
	}

	if cur, err := scanAttempt(tx.QueryRow(ctx, `SELECT `+attemptColumns+` FROM payments.payment_attempts WHERE idempotency_key = $1`, a.IdempotencyKey)); err == nil {
		if cur.OrderID == a.OrderID && cur.UserID == a.UserID && cur.AmountVND == a.AmountVND {
			return cur, true, nil
		}
		return Attempt{}, false, ErrIdempotencyConflict
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return Attempt{}, false, dependency.Wrap(err)
	}
	cur, err := scanAttempt(tx.QueryRow(ctx, `SELECT `+attemptColumns+` FROM payments.payment_attempts WHERE order_id = $1`, a.OrderID))
	if err != nil {
		return Attempt{}, false, dependency.Wrap(err)
	}
	if cur.Status == StatusProcessing || cur.Status == StatusUnknown || cur.Status == StatusCODPending {
		return Attempt{}, false, ErrActivePayment
	}
	return Attempt{}, false, ErrAttemptExists
}

func (s *PostgresStore) RecordCounterSale(ctx context.Context, sale CounterSale) (bool, error) {
	a, err := sale.attempt()
	if err != nil {
		return false, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `INSERT INTO payments.payment_attempts
		(attempt_id, order_id, user_id, idempotency_key, payment_method, amount_vnd, captured_amount_vnd, status, outcome_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) ON CONFLICT DO NOTHING`,
		a.AttemptID, a.OrderID, a.UserID, a.IdempotencyKey, a.PaymentMethod, a.AmountVND, a.CapturedAmountVND, a.Status, a.OutcomeAt, a.CreatedAt)
	if err != nil {
		return false, dependency.Wrap(err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO payments.order_payment_summary (order_id, expected_amount, captured_amount) VALUES ($1, $2, $3)
		ON CONFLICT (order_id) DO UPDATE SET expected_amount = EXCLUDED.expected_amount, captured_amount = EXCLUDED.captured_amount`,
		a.OrderID, a.AmountVND, a.CapturedAmountVND); err != nil {
		return false, dependency.Wrap(err)
	}
	return true, dependency.Wrap(tx.Commit(ctx))
}

func (s *PostgresStore) Get(ctx context.Context, attemptID string) (Attempt, error) {
	a, err := scanAttempt(s.pool.QueryRow(ctx, `SELECT `+attemptColumns+` FROM payments.payment_attempts WHERE attempt_id = $1`, attemptID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Attempt{}, ErrNotFound
	}
	return a, dependency.Wrap(err)
}

func (s *PostgresStore) GetByOrder(ctx context.Context, orderID string) (Attempt, error) {
	a, err := scanAttempt(s.pool.QueryRow(ctx, `SELECT `+attemptColumns+` FROM payments.payment_attempts WHERE order_id = $1`, orderID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Attempt{}, ErrNotFound
	}
	return a, dependency.Wrap(err)
}

func (s *PostgresStore) Apply(ctx context.Context, attemptID string, o Outcome, amountVND int64, eventID string) (Attempt, Change, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Attempt{}, Change{}, dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	cur, err := scanAttempt(tx.QueryRow(ctx, `SELECT `+attemptColumns+` FROM payments.payment_attempts WHERE attempt_id = $1 FOR UPDATE`, attemptID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Attempt{}, Change{}, ErrNotFound
	}
	if err != nil {
		return Attempt{}, Change{}, dependency.Wrap(err)
	}
	// The row lock above serialises every outcome of one attempt, so the event check below cannot race.
	if eventID != "" {
		tag, err := tx.Exec(ctx, `INSERT INTO payments.webhook_events (event_id, attempt_id, outcome) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
			eventID, attemptID, string(o))
		if err != nil {
			return Attempt{}, Change{}, dependency.Wrap(err)
		}
		if tag.RowsAffected() == 0 {
			return cur, Change{Replay: true}, nil
		}
	}
	next, ch, err := Apply(cur, o, amountVND, s.now())
	if err != nil {
		return cur, Change{}, err
	}
	if ch.Replay {
		return next, ch, dependency.Wrap(tx.Commit(ctx)) // keeps the event id recorded
	}
	if err := persist(ctx, tx, cur, next, ch); err != nil {
		return Attempt{}, Change{}, err
	}
	return next, ch, dependency.Wrap(tx.Commit(ctx))
}

func (s *PostgresStore) ApplyCODParcel(ctx context.Context, attemptID string, parcel CODParcel) (Attempt, Change, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Attempt{}, Change{}, dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	cur, err := scanAttempt(tx.QueryRow(ctx, `SELECT `+attemptColumns+` FROM payments.payment_attempts WHERE attempt_id = $1 FOR UPDATE`, attemptID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Attempt{}, Change{}, ErrNotFound
	}
	if err != nil {
		return Attempt{}, Change{}, dependency.Wrap(err)
	}
	var recorded, total int
	err = tx.QueryRow(ctx, `SELECT count(*), COALESCE(max(total_parcels), 0)
		FROM payments.cod_parcel_outcomes WHERE attempt_id = $1`, attemptID).Scan(&recorded, &total)
	if err != nil {
		return cur, Change{}, dependency.Wrap(err)
	}
	if recorded != 0 && total != parcel.TotalParcels {
		return cur, Change{}, ErrIdempotencyConflict
	}
	var previous *CODParcel
	stored := CODParcel{ShipmentID: parcel.ShipmentID, TotalParcels: total}
	err = tx.QueryRow(ctx, `SELECT collected, amount_vnd FROM payments.cod_parcel_outcomes
		WHERE attempt_id = $1 AND shipment_id = $2`, attemptID, parcel.ShipmentID).Scan(&stored.Collected, &stored.AmountVND)
	switch {
	case err == nil:
		previous = &stored
	case errors.Is(err, pgx.ErrNoRows):
		recorded++
	default:
		return cur, Change{}, dependency.Wrap(err)
	}
	next, change, err := applyCODParcel(cur, parcel, previous, recorded, s.now())
	if err != nil || change.Replay {
		return next, change, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO payments.cod_parcel_outcomes (attempt_id, shipment_id, total_parcels, collected, amount_vnd)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT (attempt_id, shipment_id)
		DO UPDATE SET collected = EXCLUDED.collected, amount_vnd = EXCLUDED.amount_vnd`,
		attemptID, parcel.ShipmentID, parcel.TotalParcels, parcel.Collected, parcel.AmountVND); err != nil {
		return cur, Change{}, dependency.Wrap(err)
	}
	if err := persist(ctx, tx, cur, next, change); err != nil {
		return cur, Change{}, err
	}
	return next, change, dependency.Wrap(tx.Commit(ctx))
}

// Close implements Store.
func (s *PostgresStore) Close(ctx context.Context, attemptID string) (Attempt, Change, error) {
	return s.CloseFor(ctx, attemptID, ReasonLateCapture, 0)
}

// CloseFor implements Store.
func (s *PostgresStore) CloseFor(ctx context.Context, attemptID, reason string, keepVND int64) (Attempt, Change, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Attempt{}, Change{}, dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	cur, err := scanAttempt(tx.QueryRow(ctx, `SELECT `+attemptColumns+` FROM payments.payment_attempts WHERE attempt_id = $1 FOR UPDATE`, attemptID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Attempt{}, Change{}, ErrNotFound
	}
	if err != nil {
		return Attempt{}, Change{}, dependency.Wrap(err)
	}
	next, ch, err := CloseFor(cur, s.now(), reason, keepVND)
	if err != nil {
		return cur, Change{}, err
	}
	if ch.LateRefundVND > 0 {
		var sum Summary
		if err := tx.QueryRow(ctx, `SELECT refunded_amount, refund_pending FROM payments.order_payment_summary WHERE order_id = $1 FOR UPDATE`, cur.OrderID).
			Scan(&sum.RefundedVND, &sum.RefundPending); err != nil {
			return Attempt{}, Change{}, dependency.Wrap(err)
		}
		ch = ch.withoutAlreadyRefunded(sum)
	}
	if !ch.Replay {
		if err := persist(ctx, tx, cur, next, ch); err != nil {
			return Attempt{}, Change{}, err
		}
	}
	return next, ch, dependency.Wrap(tx.Commit(ctx))
}

// persist writes the new attempt, the order's money totals and a refund obligation inside the caller's transaction.
func persist(ctx context.Context, tx pgx.Tx, cur, next Attempt, ch Change) error {
	attemptID := cur.AttemptID
	for _, e := range EventsFor(cur, next, ch, time.Now().UTC()) {
		if err := outbox.Insert(ctx, tx, outbox.PaymentsTable, e); err != nil {
			return dependency.Wrap(err)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE payments.payment_attempts SET status = $2, captured_amount_vnd = $3, unknown_deadline = $4, outcome_at = $5
		WHERE attempt_id = $1`, attemptID, next.Status, next.CapturedAmountVND, next.UnknownDeadline, next.OutcomeAt); err != nil {
		return dependency.Wrap(err)
	}
	if ch.CapturedVND > 0 || ch.LateRefundVND > 0 {
		if _, err := tx.Exec(ctx, `UPDATE payments.order_payment_summary SET captured_amount = captured_amount + $2, refund_pending = refund_pending + $3,
			version = version + 1 WHERE order_id = $1`, cur.OrderID, ch.CapturedVND, ch.LateRefundVND); err != nil {
			return dependency.Wrap(err)
		}
	}
	if ch.LateRefundVND > 0 {
		reason := ch.RefundReason
		if reason == "" {
			reason = ReasonLateCapture
		}
		if _, err := tx.Exec(ctx, `INSERT INTO payments.refund_obligations (order_id, attempt_id, amount_vnd, reason) VALUES ($1, $2, $3, $4)
			ON CONFLICT (attempt_id) DO NOTHING`, cur.OrderID, attemptID, ch.LateRefundVND, reason); err != nil {
			return dependency.Wrap(err)
		}
	}
	return nil
}

func (s *PostgresStore) Summary(ctx context.Context, orderID string) (Summary, error) {
	var sum Summary
	err := s.pool.QueryRow(ctx, `SELECT order_id, expected_amount, captured_amount, refunded_amount, refund_pending FROM payments.order_payment_summary WHERE order_id = $1`, orderID).
		Scan(&sum.OrderID, &sum.ExpectedVND, &sum.CapturedVND, &sum.RefundedVND, &sum.RefundPending)
	if errors.Is(err, pgx.ErrNoRows) {
		return Summary{}, ErrNotFound
	}
	return sum, dependency.Wrap(err)
}

func (s *PostgresStore) Obligations(ctx context.Context, orderID string) ([]Obligation, error) {
	rows, err := s.pool.Query(ctx, `SELECT order_id, attempt_id, amount_vnd, reason, status, provider_ref, refunded_at FROM payments.refund_obligations WHERE order_id = $1 ORDER BY id`, orderID)
	if err != nil {
		return nil, dependency.Wrap(err)
	}
	defer rows.Close()
	var out []Obligation
	for rows.Next() {
		var o Obligation
		if err := rows.Scan(&o.OrderID, &o.AttemptID, &o.AmountVND, &o.Reason, &o.Status, &o.ProviderRef, &o.RefundedAt); err != nil {
			return nil, dependency.Wrap(err)
		}
		out = append(out, o)
	}
	return out, dependency.Wrap(rows.Err())
}

// PendingRefunds implements Store.
func (s *PostgresStore) PendingRefunds(ctx context.Context, limit int) ([]Obligation, error) {
	rows, err := s.pool.Query(ctx, `SELECT order_id, attempt_id, amount_vnd, reason, status, provider_ref, refunded_at
		FROM payments.refund_obligations WHERE status = 'PENDING' ORDER BY id LIMIT $1`, max(limit, 1))
	if err != nil {
		return nil, dependency.Wrap(err)
	}
	defer rows.Close()
	var out []Obligation
	for rows.Next() {
		var o Obligation
		if err := rows.Scan(&o.OrderID, &o.AttemptID, &o.AmountVND, &o.Reason, &o.Status, &o.ProviderRef, &o.RefundedAt); err != nil {
			return nil, dependency.Wrap(err)
		}
		out = append(out, o)
	}
	return out, dependency.Wrap(rows.Err())
}

// CompleteRefund implements Store. The obligation row lock serialises concurrent completions, so the payout is
// recorded, the totals move and the event is written exactly once; the ceiling is also a CHECK constraint.
func (s *PostgresStore) CompleteRefund(ctx context.Context, attemptID, providerRef string) (Obligation, Summary, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Obligation{}, Summary{}, false, dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var o Obligation
	err = tx.QueryRow(ctx, `SELECT order_id, attempt_id, amount_vnd, reason, status, provider_ref, refunded_at
		FROM payments.refund_obligations WHERE attempt_id = $1 FOR UPDATE`, attemptID).
		Scan(&o.OrderID, &o.AttemptID, &o.AmountVND, &o.Reason, &o.Status, &o.ProviderRef, &o.RefundedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Obligation{}, Summary{}, false, ErrNotFound
	}
	if err != nil {
		return Obligation{}, Summary{}, false, dependency.Wrap(err)
	}
	readSummary := func() (Summary, error) {
		var sum Summary
		err := tx.QueryRow(ctx, `SELECT order_id, expected_amount, captured_amount, refunded_amount, refund_pending FROM payments.order_payment_summary WHERE order_id = $1`, o.OrderID).
			Scan(&sum.OrderID, &sum.ExpectedVND, &sum.CapturedVND, &sum.RefundedVND, &sum.RefundPending)
		return sum, dependency.Wrap(err)
	}
	if o.Status == ObligationDone {
		sum, err := readSummary()
		return o, sum, false, err
	}
	at := s.now()
	tag, err := tx.Exec(ctx, `UPDATE payments.order_payment_summary SET refund_pending = refund_pending - $2, refunded_amount = refunded_amount + $2, version = version + 1
		WHERE order_id = $1 AND refund_pending >= $2 AND refunded_amount + $2 <= captured_amount`, o.OrderID, o.AmountVND)
	if err != nil {
		return Obligation{}, Summary{}, false, dependency.Wrap(err)
	}
	if tag.RowsAffected() == 0 {
		return Obligation{}, Summary{}, false, ErrRefundCeiling
	}
	if _, err := tx.Exec(ctx, `UPDATE payments.refund_obligations SET status = 'DONE', provider_ref = $2, refunded_at = $3 WHERE attempt_id = $1`, attemptID, providerRef, at); err != nil {
		return Obligation{}, Summary{}, false, dependency.Wrap(err)
	}
	o.Status, o.ProviderRef, o.RefundedAt = ObligationDone, providerRef, &at
	sum, err := readSummary()
	if err != nil {
		return Obligation{}, Summary{}, false, err
	}
	var method string
	if err := tx.QueryRow(ctx, `SELECT payment_method FROM payments.payment_attempts WHERE attempt_id = $1`, attemptID).Scan(&method); err != nil {
		return Obligation{}, Summary{}, false, dependency.Wrap(err)
	}
	if err := outbox.Insert(ctx, tx, outbox.PaymentsTable, RefundedEvent(o, sum, Attempt{PaymentMethod: method}.Method(), at)); err != nil {
		return Obligation{}, Summary{}, false, dependency.Wrap(err)
	}
	return o, sum, true, dependency.Wrap(tx.Commit(ctx))
}

func (s *PostgresStore) ReserveRefund(ctx context.Context, orderID, reservationID string, amountVND int64) (Summary, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Summary{}, dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var sum Summary
	err = tx.QueryRow(ctx, `SELECT order_id, expected_amount, captured_amount, refunded_amount, refund_pending
		FROM payments.order_payment_summary WHERE order_id = $1 FOR UPDATE`, orderID).
		Scan(&sum.OrderID, &sum.ExpectedVND, &sum.CapturedVND, &sum.RefundedVND, &sum.RefundPending)
	if errors.Is(err, pgx.ErrNoRows) {
		return Summary{}, ErrNotFound
	}
	if err != nil {
		return Summary{}, dependency.Wrap(err)
	}
	if reservationID != "" {
		var existingOrder, existingStatus string
		var existingAmount int64
		err := tx.QueryRow(ctx, `SELECT order_id, amount_vnd, status FROM payments.refund_reservations WHERE reservation_id = $1 FOR UPDATE`, reservationID).
			Scan(&existingOrder, &existingAmount, &existingStatus)
		if err == nil {
			if existingOrder != orderID || existingAmount != amountVND {
				return sum, ErrIdempotencyConflict
			}
			return sum, dependency.Wrap(tx.Commit(ctx))
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return Summary{}, dependency.Wrap(err)
		}
	}
	if amountVND <= 0 {
		return sum, ErrRefundCeiling
	}
	tag, err := tx.Exec(ctx, `UPDATE payments.order_payment_summary
		SET refund_pending = refund_pending + $2, version = version + 1
		WHERE order_id = $1 AND captured_amount >= refunded_amount + refund_pending + $2`, orderID, amountVND)
	if err != nil {
		return Summary{}, dependency.Wrap(err)
	}
	if tag.RowsAffected() == 0 {
		return sum, ErrRefundCeiling
	}
	if reservationID != "" {
		if _, err := tx.Exec(ctx, `INSERT INTO payments.refund_reservations (reservation_id, order_id, amount_vnd, status)
			VALUES ($1, $2, $3, 'PENDING')`, reservationID, orderID, amountVND); err != nil {
			return Summary{}, dependency.Wrap(err)
		}
	}
	sum.RefundPending += amountVND
	return sum, dependency.Wrap(tx.Commit(ctx))
}

func (s *PostgresStore) CompleteRefundReservation(ctx context.Context, orderID, reservationID string, amountVND int64, providerRef, reason string) (Summary, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Summary{}, dependency.Wrap(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var sum Summary
	err = tx.QueryRow(ctx, `SELECT order_id, expected_amount, captured_amount, refunded_amount, refund_pending
		FROM payments.order_payment_summary WHERE order_id = $1 FOR UPDATE`, orderID).
		Scan(&sum.OrderID, &sum.ExpectedVND, &sum.CapturedVND, &sum.RefundedVND, &sum.RefundPending)
	if errors.Is(err, pgx.ErrNoRows) {
		return Summary{}, ErrNotFound
	}
	if err != nil {
		return Summary{}, dependency.Wrap(err)
	}
	if reservationID != "" {
		var resOrder, resStatus string
		var resAmt int64
		err := tx.QueryRow(ctx, `SELECT order_id, amount_vnd, status FROM payments.refund_reservations WHERE reservation_id = $1 FOR UPDATE`, reservationID).
			Scan(&resOrder, &resAmt, &resStatus)
		if err == nil {
			if resOrder != orderID {
				return sum, ErrIdempotencyConflict
			}
			if resStatus == ObligationDone {
				return sum, dependency.Wrap(tx.Commit(ctx))
			}
			if amountVND <= 0 {
				amountVND = resAmt
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return Summary{}, dependency.Wrap(err)
		}
	}
	if amountVND <= 0 {
		return sum, ErrRefundCeiling
	}
	tag, err := tx.Exec(ctx, `UPDATE payments.order_payment_summary
		SET refund_pending = refund_pending - $2, refunded_amount = refunded_amount + $2, version = version + 1
		WHERE order_id = $1 AND refund_pending >= $2 AND refunded_amount + $2 <= captured_amount`, orderID, amountVND)
	if err != nil {
		return Summary{}, dependency.Wrap(err)
	}
	if tag.RowsAffected() == 0 {
		return sum, ErrRefundCeiling
	}
	at := s.now()
	if reservationID != "" {
		if _, err := tx.Exec(ctx, `UPDATE payments.refund_reservations SET status = 'DONE', provider_ref = $2, completed_at = $3 WHERE reservation_id = $1`,
			reservationID, providerRef, at); err != nil {
			return Summary{}, dependency.Wrap(err)
		}
	}
	sum.RefundPending -= amountVND
	sum.RefundedVND += amountVND
	var attemptID, method string
	if err := tx.QueryRow(ctx, `SELECT attempt_id, payment_method FROM payments.payment_attempts WHERE order_id = $1 LIMIT 1`, orderID).Scan(&attemptID, &method); err != nil {
		return Summary{}, dependency.Wrap(err)
	}
	o := Obligation{OrderID: orderID, AttemptID: attemptID, AmountVND: amountVND, Reason: reason, Status: ObligationDone, ProviderRef: providerRef, RefundedAt: &at}
	if err := outbox.Insert(ctx, tx, outbox.PaymentsTable, RefundedEvent(o, sum, Attempt{PaymentMethod: method}.Method(), at)); err != nil {
		return Summary{}, dependency.Wrap(err)
	}
	return sum, dependency.Wrap(tx.Commit(ctx))
}

func (s *PostgresStore) Metrics(ctx context.Context, since *time.Time) (Totals, error) {
	var collected, obligationsRefunded, rmaRefunded int64
	if err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(COALESCE(NULLIF(captured_amount_vnd, 0), amount_vnd)), 0)
		FROM payments.payment_attempts
		WHERE status IN ('CAPTURED', 'COLLECTED')
		  AND ($1::timestamptz IS NULL OR COALESCE(outcome_at, created_at) >= $1)
	`, since).Scan(&collected); err != nil {
		return Totals{}, dependency.Wrap(err)
	}
	if err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(amount_vnd), 0)
		FROM payments.refund_obligations
		WHERE status = 'DONE' AND ($1::timestamptz IS NULL OR COALESCE(refunded_at, created_at) >= $1)
	`, since).Scan(&obligationsRefunded); err != nil {
		return Totals{}, dependency.Wrap(err)
	}
	if err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(amount_vnd), 0)
		FROM payments.refund_reservations
		WHERE status = 'DONE' AND ($1::timestamptz IS NULL OR COALESCE(completed_at, created_at) >= $1)
	`, since).Scan(&rmaRefunded); err != nil {
		return Totals{}, dependency.Wrap(err)
	}
	totals := Totals{GrossCollectedVND: collected, TotalRefundedVND: obligationsRefunded + rmaRefunded}
	if err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(refund_pending), 0), COUNT(*)
		FROM payments.order_payment_summary
		WHERE refund_pending > 0
	`).Scan(&totals.PendingRefundsVND, &totals.PendingRefundOrderCount); err != nil {
		return Totals{}, dependency.Wrap(err)
	}
	return totals, nil
}
