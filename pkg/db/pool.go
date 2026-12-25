package db

import (
	"context"
	"fmt"
	"os"
	"strconv"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/telemetry"
)

const (
	MaxConnsEnvVar = "DB_MAX_CONNS"
	MinConnsEnvVar = "DB_MIN_CONNS"

	defaultMaxConns = 3
	defaultMinConns = 1
	smallestPool    = 2
	largestPool     = 200
)

func poolSize() (int32, int32, error) {
	maxConns, err := connsFromEnv(MaxConnsEnvVar, defaultMaxConns, smallestPool, largestPool)
	if err != nil {
		return 0, 0, err
	}
	minConns, err := connsFromEnv(MinConnsEnvVar, defaultMinConns, 0, int(maxConns))
	if err != nil {
		return 0, 0, err
	}
	return maxConns, minConns, nil
}

func connsFromEnv(name string, fallback, lowest, highest int) (int32, error) {
	value := os.Getenv(name)
	if value == "" {
		return int32(fallback), nil
	}
	conns, err := strconv.Atoi(value)
	if err != nil || conns < lowest || conns > highest {
		return 0, fmt.Errorf("%s must be a number between %d and %d", name, lowest, highest)
	}
	return int32(conns), nil
}

func registerPoolMetrics(pool *pgxpool.Pool, schema string) {
	telemetry.DefaultRegistry().RegisterCollector(func(context.Context) []telemetry.GaugeSample {
		stat := pool.Stat()
		sample := func(name, help string, value float64) telemetry.GaugeSample {
			return telemetry.GaugeSample{Name: name, Help: help, Labels: map[string]string{"schema": schema}, Value: value}
		}
		return []telemetry.GaugeSample{
			sample("commercelab_db_pool_max_connections", "Largest number of connections the pool may open.", float64(stat.MaxConns())),
			sample("commercelab_db_pool_acquired_connections", "Connections in use.", float64(stat.AcquiredConns())),
			sample("commercelab_db_pool_idle_connections", "Open connections waiting for work.", float64(stat.IdleConns())),
			sample("commercelab_db_pool_saturation", "Share of the pool in use, from 0 to 1.", float64(stat.AcquiredConns())/float64(stat.MaxConns())),
			sample("commercelab_db_pool_empty_acquire_total", "Acquisitions that had to wait for a connection.", float64(stat.EmptyAcquireCount())),
			sample("commercelab_db_pool_canceled_acquire_total", "Acquisitions that gave up before getting a connection.", float64(stat.CanceledAcquireCount())),
		}
	})
}
