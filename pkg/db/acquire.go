package db

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const AcquireTimeoutEnvVar = "DB_ACQUIRE_TIMEOUT"

const defaultAcquireTimeout = 5 * time.Second

type acquireDeadline struct{ limit time.Duration }

type cancelKey struct{}

func (a acquireDeadline) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	bounded, cancel := context.WithTimeout(ctx, a.limit)
	return context.WithValue(bounded, cancelKey{}, cancel)
}

func (a acquireDeadline) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireEndData) {
	if cancel, ok := ctx.Value(cancelKey{}).(context.CancelFunc); ok {
		cancel()
	}
}

func (acquireDeadline) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (acquireDeadline) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func acquireTimeout() (time.Duration, error) {
	value := os.Getenv(AcquireTimeoutEnvVar)
	if value == "" {
		return defaultAcquireTimeout, nil
	}
	limit, err := time.ParseDuration(value)
	if err != nil || limit <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration such as %s", AcquireTimeoutEnvVar, defaultAcquireTimeout)
	}
	return limit, nil
}
