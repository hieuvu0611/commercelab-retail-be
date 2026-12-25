//go:build integration

package db

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
)

func TestPostgresCancelsSlowStatementsAndLockWaits(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL_ORDERS")
	if dsn == "" {
		t.Skip("DATABASE_URL_ORDERS is not set; run `make test-integration`")
	}
	t.Setenv(StatementTimeoutEnvVar, "1s")
	t.Setenv(LockTimeoutEnvVar, "200ms")
	ctx := context.Background()
	pool, err := ConnectPostgres(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	_, err = pool.Exec(ctx, `SELECT pg_sleep(3)`)
	assertCancelled(t, err, "57014")

	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(ctx) })
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('db.limits.test'))`); err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('db.limits.test'))`)
	assertCancelled(t, err, "55P03")
}

func assertCancelled(t *testing.T, err error, code string) {
	t.Helper()
	var state interface{ SQLState() string }
	if !errors.As(err, &state) || state.SQLState() != code {
		t.Fatalf("err = %v, want SQLSTATE %s", err, code)
	}
	if !dependency.IsUnavailable(err) {
		t.Fatalf("%s must answer 503", code)
	}
}
