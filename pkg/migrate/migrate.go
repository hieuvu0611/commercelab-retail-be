// Package migrate applies versioned SQL migrations (goose) to a service's Postgres schema.
package migrate

import (
	"context"
	"database/sql"
	"fmt"
	"hash/fnv"
	"io/fs"
	"os"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

// StartEnvVar turns on automatic migrations when a service starts.
const StartEnvVar = "MIGRATE_ON_START"

const (
	LockTimeoutEnvVar = "MIGRATE_LOCK_TIMEOUT"
	LockWaitEnvVar    = "MIGRATE_LOCK_WAIT"

	defaultLockTimeout = 5 * time.Second
	defaultLockWait    = time.Minute
)

// EnabledOnStart reports whether MIGRATE_ON_START is set to "true".
func EnabledOnStart() bool {
	return os.Getenv(StartEnvVar) == "true"
}

// Up applies every pending migration found at the root of fsys.
//
// The DSN must carry the service's search_path (for example "...&search_path=iam"),
// so the migration history table and all objects are created in the service's own schema.
// It returns the migrations that were applied; running it again returns an empty list.
func Up(ctx context.Context, dsn string, fsys fs.FS) ([]*goose.MigrationResult, error) {
	sqlDB, lockID, err := open(dsn)
	if err != nil {
		return nil, err
	}
	defer sqlDB.Close()

	wait, err := durationFromEnv(LockWaitEnvVar, defaultLockWait, time.Second)
	if err != nil {
		return nil, err
	}
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockID(lockID), lock.WithLockTimeout(1, uint64(wait/time.Second)))
	if err != nil {
		return nil, fmt.Errorf("create migration lock: %w", err)
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, fsys, goose.WithSessionLocker(locker))
	if err != nil {
		return nil, fmt.Errorf("load migrations: %w", err)
	}
	results, err := provider.Up(ctx)
	if err != nil {
		return results, fmt.Errorf("apply migrations: %w", err)
	}
	return results, nil
}

func open(dsn string) (*sql.DB, int64, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, 0, fmt.Errorf("open migration connection: %w", err)
	}
	timeout, err := durationFromEnv(LockTimeoutEnvVar, defaultLockTimeout, time.Millisecond)
	if err != nil {
		return nil, 0, err
	}
	cfg.RuntimeParams["lock_timeout"] = strconv.FormatInt(timeout.Milliseconds(), 10)
	return stdlib.OpenDB(*cfg), lockID(cfg.RuntimeParams["search_path"]), nil
}

func lockID(schema string) int64 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte("goose:" + schema))
	return int64(hash.Sum64())
}

func durationFromEnv(name string, fallback, minimum time.Duration) (time.Duration, error) {
	value := os.Getenv(name)
	if value == "" {
		return fallback, nil
	}
	duration, err := time.ParseDuration(value)
	if err != nil || duration < minimum {
		return 0, fmt.Errorf("%s must be a duration of at least %s", name, minimum)
	}
	return duration, nil
}
