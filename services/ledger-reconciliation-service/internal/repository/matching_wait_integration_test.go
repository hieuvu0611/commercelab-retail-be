//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/db"
)

func TestPostgresMatchingWaitsForARunningMatchLongerThanTheDefaultLimits(t *testing.T) {
	t.Setenv(db.StatementTimeoutEnvVar, "400ms")
	t.Setenv(db.LockTimeoutEnvVar, "200ms")
	b := newPostgresBooks(t)
	at := time.Date(2030, 3, 10, 5, 0, 0, 0, time.UTC)
	orderID, _ := b.collect(t, "O-WAIT", 100000, at)
	batchID := b.importStatement(t, at, "TX-"+b.run+","+orderID+",COLLECTION,100000,1000,99000")

	holder, err := b.pool.Begin(b.ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if err := lockMatching(b.ctx, holder); err != nil {
		t.Fatal(err)
	}
	released := make(chan error, 1)
	go func() {
		time.Sleep(time.Second)
		released <- holder.Rollback(context.Background())
	}()

	if _, err := b.match(batchID); err != nil {
		t.Fatalf("match = %v", err)
	}
	if err := <-released; err != nil {
		t.Fatal(err)
	}
}
