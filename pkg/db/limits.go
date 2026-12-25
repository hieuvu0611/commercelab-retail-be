package db

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

const (
	StatementTimeoutEnvVar = "DB_STATEMENT_TIMEOUT"
	LockTimeoutEnvVar      = "DB_LOCK_TIMEOUT"
)

const (
	defaultStatementTimeout = 15 * time.Second
	defaultLockTimeout      = 2 * time.Second
)

func setQueryLimits(params map[string]string) error {
	for _, limit := range []struct {
		env, param string
		fallback   time.Duration
	}{
		{StatementTimeoutEnvVar, "statement_timeout", defaultStatementTimeout},
		{LockTimeoutEnvVar, "lock_timeout", defaultLockTimeout},
	} {
		duration, err := durationFromEnv(limit.env, limit.fallback)
		if err != nil {
			return err
		}
		params[limit.param] = strconv.FormatInt(duration.Milliseconds(), 10)
	}
	return nil
}

func durationFromEnv(name string, fallback time.Duration) (time.Duration, error) {
	value := os.Getenv(name)
	if value == "" {
		return fallback, nil
	}
	duration, err := time.ParseDuration(value)
	if err != nil || duration < time.Millisecond {
		return 0, fmt.Errorf("%s must be a duration of at least 1ms such as %s", name, fallback)
	}
	return duration, nil
}
