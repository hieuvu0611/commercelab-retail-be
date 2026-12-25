package svcclient

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"sync"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
)

const (
	DefaultBreakerThreshold = 5
	DefaultBreakerCooldown  = 10 * time.Second
	maxRetryDelay           = 2 * time.Second
)

var ErrCircuitOpen = errors.New("circuit breaker is open")

type verdict int

const (
	verdictSuccess verdict = iota
	verdictFailure
	verdictUnknown
)

type breaker struct {
	failures  int
	openUntil time.Time
	probing   bool
}

type breakers struct {
	mu        sync.Mutex
	threshold int
	cooldown  time.Duration
	hosts     map[string]*breaker
}

func (b *breakers) admit(host string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.hosts == nil {
		b.hosts = map[string]*breaker{}
	}
	state := b.hosts[host]
	if state == nil {
		state = &breaker{}
		b.hosts[host] = state
	}
	if state.failures < b.threshold {
		return true
	}
	if state.probing || time.Now().Before(state.openUntil) {
		return false
	}
	state.probing = true
	return true
}

func (b *breakers) record(host string, result verdict) {
	b.mu.Lock()
	defer b.mu.Unlock()
	state := b.hosts[host]
	state.probing = false
	switch result {
	case verdictSuccess:
		state.failures = 0
	case verdictFailure:
		state.failures++
		if state.failures >= b.threshold {
			state.openUntil = time.Now().Add(b.cooldown)
		}
	}
}

func (c *Client) guarded(ctx context.Context, method, target string, o Options, payload []byte, out any) (Response, bool, error) {
	parsed, err := url.Parse(target)
	if err != nil {
		return Response{}, false, fmt.Errorf("build request: %w", err)
	}
	if !c.breakers.admit(parsed.Host) {
		return Response{}, false, fmt.Errorf("%w: %w for %s", dependency.ErrUnavailable, ErrCircuitOpen, parsed.Host)
	}
	res, again, err := c.once(ctx, method, target, o, payload, out)
	c.breakers.record(parsed.Host, judge(ctx, err))
	return res, again, err
}

func judge(ctx context.Context, err error) verdict {
	var apiErr *APIError
	switch {
	case err == nil:
		return verdictSuccess
	case ctx.Err() != nil:
		return verdictUnknown
	case errors.As(err, &apiErr):
		if retryableStatus(apiErr.Status) {
			return verdictFailure
		}
		return verdictSuccess
	case errors.Is(err, dependency.ErrUnavailable):
		return verdictFailure
	default:
		return verdictUnknown
	}
}

func backoff(base time.Duration, attempt int) time.Duration {
	delay := min(base<<min(attempt-1, 16), maxRetryDelay)
	return delay/2 + rand.N(delay/2+1)
}
