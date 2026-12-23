//go:build integration

package attempt

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/db"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	resilienceOrders = 20
	orderAmount      = 660000
)

type resilienceRun struct {
	ctx   context.Context
	pool  *pgxpool.Pool
	store *PostgresStore
	id    string
}

func newResilienceRun(t *testing.T) resilienceRun {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL_PAYMENTS")
	if dsn == "" {
		t.Skip("DATABASE_URL_PAYMENTS is not set; run `make test-integration`")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	t.Cleanup(cancel)
	pool, err := db.ConnectPostgres(ctx, dsn)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(pool.Close)
	run := resilienceRun{ctx: ctx, pool: pool, store: NewPostgresStore(pool), id: fmt.Sprintf("rs%d", time.Now().UnixNano()%1_000_000_000)}
	t.Cleanup(func() {
		for _, statement := range []string{
			`DELETE FROM payments.webhook_events WHERE attempt_id LIKE '%'||$1||'%'`,
			`DELETE FROM payments.refund_obligations WHERE order_id LIKE '%'||$1||'%'`,
			`DELETE FROM payments.refund_reservations WHERE order_id LIKE '%'||$1||'%'`,
			`DELETE FROM payments.payment_attempts WHERE order_id LIKE '%'||$1||'%'`,
			`DELETE FROM payments.order_payment_summary WHERE order_id LIKE '%'||$1||'%'`,
			`DELETE FROM payments.outbox_events WHERE aggregate_id LIKE '%'||$1||'%'`,
		} {
			if _, err := pool.Exec(context.Background(), statement, run.id); err != nil {
				t.Errorf("clean up: %v", err)
			}
		}
	})
	return run
}

func (r resilienceRun) attempt(t *testing.T, scenario string, number int) Attempt {
	t.Helper()
	order := fmt.Sprintf("O-%s-%s-%d", scenario, r.id, number)
	a := Attempt{AttemptID: "PAY-" + order, OrderID: order, UserID: "u-" + r.id, IdempotencyKey: "pay-" + order, AmountVND: orderAmount}
	if _, _, err := r.store.Create(r.ctx, a); err != nil {
		t.Fatal(err)
	}
	return a
}

func (r resilienceRun) assertOwedBack(t *testing.T, a Attempt) {
	t.Helper()
	got, err := r.store.GetByOrder(r.ctx, a.OrderID)
	if err != nil {
		t.Fatal(err)
	}
	sum, err := r.store.Summary(r.ctx, a.OrderID)
	if err != nil {
		t.Fatal(err)
	}
	obligations, err := r.store.Obligations(r.ctx, a.OrderID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusCapturedLate || sum.CapturedVND != orderAmount || sum.RefundPending != orderAmount || sum.RefundedVND != 0 ||
		len(obligations) != 1 || obligations[0].AmountVND != orderAmount {
		t.Fatalf("%s: status %s, summary %+v, obligations %+v", a.OrderID, got.Status, sum, obligations)
	}
}

func TestPostgresCancellingAtTheMomentOfPaymentOwesTheMoneyBack(t *testing.T) {
	r := newResilienceRun(t)
	for i := range resilienceOrders {
		a := r.attempt(t, "cancel", i)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, _, err := r.store.Apply(r.ctx, a.AttemptID, OutcomeCaptured, orderAmount, ""); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if _, _, err := r.store.CloseFor(r.ctx, a.AttemptID, ReasonOrderCancelled, 0); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		r.assertOwedBack(t, a)
	}
}

func TestPostgresPaymentAfterExpiryOwesTheMoneyBack(t *testing.T) {
	r := newResilienceRun(t)
	for i := range resilienceOrders {
		a := r.attempt(t, "expiry", i)
		if _, _, err := r.store.Close(r.ctx, a.AttemptID); err != nil {
			t.Fatal(err)
		}
		if _, _, err := r.store.Apply(r.ctx, a.AttemptID, OutcomeCaptured, orderAmount, ""); err != nil {
			t.Fatal(err)
		}
		r.assertOwedBack(t, a)
	}
}

func TestPostgresADoubleRefundPaysOnce(t *testing.T) {
	r := newResilienceRun(t)
	for i := range resilienceOrders {
		a := r.attempt(t, "refund", i)
		reservation := fmt.Sprintf("res-%s-%d", r.id, i)
		if _, _, err := r.store.Apply(r.ctx, a.AttemptID, OutcomeCaptured, orderAmount, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := r.store.ReserveRefund(r.ctx, a.OrderID, reservation, orderAmount); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := r.store.CompleteRefundReservation(r.ctx, a.OrderID, reservation, orderAmount, "SIM-RF", ReasonRMARefund); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		sum, err := r.store.Summary(r.ctx, a.OrderID)
		if err != nil {
			t.Fatal(err)
		}
		var events int
		if err := r.pool.QueryRow(r.ctx, `SELECT COUNT(*) FROM payments.outbox_events WHERE aggregate_id = $1 AND event_type = 'payment.refunded.v1'`, a.OrderID).Scan(&events); err != nil {
			t.Fatal(err)
		}
		if sum.RefundedVND != orderAmount || sum.RefundPending != 0 || events != 1 {
			t.Fatalf("%s: summary %+v, refunded events %d", a.OrderID, sum, events)
		}
	}
}
