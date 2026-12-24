package ordermail

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/mail"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/peers"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	giveUpAfter = 48 * time.Hour
	firstRetry  = time.Minute
	longestWait = time.Hour
)

type Contacts interface {
	Email(ctx context.Context, userID string) (string, error)
}

type Queue struct {
	pool     *pgxpool.Pool
	contacts Contacts
	sender   mail.Sender
}

func New(pool *pgxpool.Pool, contacts Contacts, sender mail.Sender) *Queue {
	return &Queue{pool: pool, contacts: contacts, sender: sender}
}

func (q *Queue) Enqueue(ctx context.Context, eventID, userID, subject, body string) error {
	_, err := q.pool.Exec(ctx, `
		INSERT INTO notifications.email_deliveries (event_id, recipient_id, subject, body)
		SELECT $1, $2::varchar(64), $3, $4
		WHERE NOT EXISTS (SELECT 1 FROM notifications.pii_erasure_tombstones WHERE user_id = $2)
		ON CONFLICT (event_id, recipient_id) DO NOTHING`, eventID, userID, subject, body)
	return err
}

func (q *Queue) DeliverDue(ctx context.Context, now time.Time) error {
	for {
		delivered, err := q.deliverOne(ctx, now)
		if err != nil || !delivered {
			return err
		}
	}
}

func retryAfter(attempts int) time.Duration {
	wait := firstRetry
	for range attempts {
		wait *= 2
		if wait >= longestWait {
			return longestWait
		}
	}
	return wait
}

func (q *Queue) deliverOne(ctx context.Context, now time.Time) (bool, error) {
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var eventID, userID, subject, body string
	var attempts int
	var createdAt time.Time
	err = tx.QueryRow(ctx, `
		SELECT event_id, recipient_id, subject, body, attempts, created_at FROM notifications.email_deliveries
		WHERE status = 'PENDING' AND next_attempt_at <= $1
		ORDER BY next_attempt_at LIMIT 1 FOR UPDATE SKIP LOCKED`, now).
		Scan(&eventID, &userID, &subject, &body, &attempts, &createdAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	status, next := "SENT", now
	if err := q.send(ctx, userID, subject, body); errors.Is(err, peers.ErrNotFound) {
		status = "SKIPPED"
	} else if err != nil {
		log.Printf("[notification-service] mail for event %s was not sent: %v", eventID, err)
		status, next = "PENDING", now.Add(retryAfter(attempts))
		if now.Sub(createdAt) > giveUpAfter {
			status = "FAILED"
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE notifications.email_deliveries SET status = $3, attempts = attempts + 1, next_attempt_at = $4
		WHERE event_id = $1 AND recipient_id = $2`, eventID, userID, status, next); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func (q *Queue) send(ctx context.Context, userID, subject, body string) error {
	address, err := q.contacts.Email(ctx, userID)
	if err != nil {
		return err
	}
	return q.sender.Send(ctx, mail.Message{To: address, Subject: subject, Body: body})
}

func (q *Queue) Run(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		if err := q.DeliverDue(ctx, time.Now()); err != nil && ctx.Err() == nil {
			log.Printf("[notification-service] mail queue: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
