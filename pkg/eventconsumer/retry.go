package eventconsumer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/svcclient"
)

const (
	maxAttemptsEnv      = "EVENT_MAX_ATTEMPTS"
	unavailableLimitEnv = "EVENT_UNAVAILABLE_PARK_AFTER"

	defaultMaxAttempts      = 8
	defaultUnavailableLimit = time.Hour
	maxRetryDelay           = 30 * time.Second
)

var transientSQLClasses = map[string]bool{"08": true, "25": true, "40": true, "53": true, "55": true, "57": true, "58": true}

type permanentError struct{ cause error }

func (p permanentError) Error() string { return p.cause.Error() }

func (p permanentError) Unwrap() error { return p.cause }

func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{cause: err}
}

func IsPermanent(err error) bool {
	var permanent permanentError
	return errors.As(err, &permanent)
}

type retryPolicy struct {
	maxAttempts      int
	delay            time.Duration
	maxDelay         time.Duration
	unavailableLimit time.Duration
}

func policyFromEnv(cfg Config) (retryPolicy, error) {
	policy := retryPolicy{maxAttempts: defaultMaxAttempts, delay: cfg.RetryDelay, maxDelay: maxRetryDelay, unavailableLimit: defaultUnavailableLimit}
	if policy.delay <= 0 {
		policy.delay = defaultRetryDelay
	}
	if raw := os.Getenv(maxAttemptsEnv); raw != "" {
		attempts, err := strconv.Atoi(raw)
		if err != nil || attempts < 1 {
			return policy, fmt.Errorf("%s must be a number of at least 1", maxAttemptsEnv)
		}
		policy.maxAttempts = attempts
	}
	if raw := os.Getenv(unavailableLimitEnv); raw != "" {
		limit, err := time.ParseDuration(raw)
		if err != nil || limit < time.Minute {
			return policy, fmt.Errorf("%s must be a duration of at least 1m", unavailableLimitEnv)
		}
		policy.unavailableLimit = limit
	}
	return policy, nil
}

type outcome int

const (
	outcomeHandled outcome = iota
	outcomeParked
	outcomeStopped
)

type processResult struct {
	outcome  outcome
	attempts int
	err      error
}

func process(ctx context.Context, h Handler, e events.DomainEvent, policy retryPolicy) processResult {
	delay := policy.delay
	failures := 0
	var unavailableSince time.Time
	for attempts := 1; ; attempts++ {
		if ctx.Err() != nil {
			return processResult{outcome: outcomeStopped}
		}
		err := invoke(ctx, h, e)
		if ctx.Err() != nil && err != nil {
			return processResult{outcome: outcomeStopped}
		}
		if err == nil {
			return processResult{outcome: outcomeHandled, attempts: attempts}
		}
		parked := processResult{outcome: outcomeParked, attempts: attempts, err: err}
		switch {
		case IsPermanent(err):
			return parked
		case isTransient(err):
			if unavailableSince.IsZero() {
				unavailableSince = time.Now()
			}
			if time.Since(unavailableSince) >= policy.unavailableLimit {
				return parked
			}
		default:
			unavailableSince = time.Time{}
			if failures++; failures >= policy.maxAttempts {
				return parked
			}
		}
		log.Printf("[eventconsumer] event %s (%s) failed, will retry in %s: %v", e.EventID, e.EventType, delay, err)
		if !pause(ctx, delay) {
			return processResult{outcome: outcomeStopped}
		}
		delay = min(delay*2, policy.maxDelay)
	}
}

func invoke(ctx context.Context, h Handler, e events.DomainEvent) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("handler panicked: %v", recovered)
		}
	}()
	return h(ctx, e)
}

func pause(ctx context.Context, delay time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(delay):
		return true
	}
}

func isTransient(err error) bool {
	var apiErr *svcclient.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status == http.StatusTooManyRequests || apiErr.Status > http.StatusInternalServerError
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return len(pgErr.Code) >= 2 && transientSQLClasses[pgErr.Code[:2]]
	}
	var netErr net.Error
	var connectErr *pgconn.ConnectError
	return dependency.IsUnavailable(err) || errors.As(err, &netErr) || errors.As(err, &connectErr) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || pgconn.SafeToRetry(err) ||
		mongo.IsNetworkError(err) || mongo.IsTimeout(err)
}
