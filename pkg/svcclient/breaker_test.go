package svcclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
)

func switchableServer(t *testing.T) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var calls, status atomic.Int32
	status.Store(http.StatusServiceUnavailable)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(int(status.Load()))
		_, _ = w.Write([]byte(`{"data":{}}`))
	}))
	t.Cleanup(server.Close)
	return server, &calls, &status
}

func get(c *Client, url string) error {
	_, err := c.Do(context.Background(), http.MethodGet, url, Options{}, nil, nil)
	return err
}

func TestCircuitOpensAfterRepeatedFailuresAndClosesAfterAProbe(t *testing.T) {
	server, calls, status := switchableServer(t)
	c := New(Config{BreakerThreshold: 3, BreakerCooldown: 50 * time.Millisecond})
	for range 3 {
		_ = get(c, server.URL)
	}
	err := get(c, server.URL)
	if !errors.Is(err, ErrCircuitOpen) || !dependency.IsUnavailable(err) || calls.Load() != 3 {
		t.Fatalf("err = %v after %d calls", err, calls.Load())
	}
	time.Sleep(60 * time.Millisecond)
	status.Store(http.StatusOK)
	if err := get(c, server.URL); err != nil {
		t.Fatalf("probe failed: %v", err)
	}
	if err := get(c, server.URL); err != nil || calls.Load() != 5 {
		t.Fatalf("circuit stayed open: %v after %d calls", err, calls.Load())
	}
}

func TestApplicationErrorsDoNotOpenTheCircuit(t *testing.T) {
	server, calls, status := switchableServer(t)
	c := New(Config{BreakerThreshold: 2})
	for _, code := range []int32{http.StatusBadRequest, http.StatusInternalServerError} {
		status.Store(code)
		for range 4 {
			if err := get(c, server.URL); errors.Is(err, ErrCircuitOpen) {
				t.Fatalf("status %d opened the circuit", code)
			}
		}
	}
	if calls.Load() != 8 {
		t.Fatalf("calls = %d", calls.Load())
	}
}

func TestBackoffGrowsWithJitterAndIsCapped(t *testing.T) {
	for attempt, limit := range map[int]time.Duration{1: 100 * time.Millisecond, 2: 200 * time.Millisecond, 3: 400 * time.Millisecond, 40: maxRetryDelay} {
		for range 20 {
			if delay := backoff(100*time.Millisecond, attempt); delay < limit/2 || delay > limit {
				t.Fatalf("attempt %d delay = %s, want within [%s, %s]", attempt, delay, limit/2, limit)
			}
		}
	}
}
