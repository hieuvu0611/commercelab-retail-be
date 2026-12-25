package db

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func ConnectPostgres(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	cfg, err := poolConfig(dsn)
	if err != nil {
		return nil, err
	}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	pingErr := retryStartup(ctx, startupAttempts, startupRetryDelay, func() error {
		pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		return pool.Ping(pingCtx)
	})
	if pingErr != nil {
		pool.Close()
		return nil, pingErr
	}
	registerPoolMetrics(pool, cfg.ConnConfig.RuntimeParams["search_path"])
	return pool, nil
}

func poolConfig(dsn string) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	if cfg.MaxConns, cfg.MinConns, err = poolSize(); err != nil {
		return nil, err
	}
	cfg.MaxConnLifetime = 30 * time.Minute
	cfg.MaxConnIdleTime = 5 * time.Minute

	limit, err := durationFromEnv(AcquireTimeoutEnvVar, defaultAcquireTimeout)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.Tracer = acquireDeadline{limit: limit}
	if err := setQueryLimits(cfg.ConnConfig.RuntimeParams); err != nil {
		return nil, err
	}
	return cfg, nil
}
