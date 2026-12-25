package httpserver

import (
	"context"
	"log"
	"maps"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
)

const (
	readyPath    = "/ready"
	checkTimeout = 2 * time.Second
)

type Check func(ctx context.Context) error

var (
	checksMu   sync.Mutex
	registered = map[string]Check{}
)

func RequireReady(dependency string, check Check) {
	checksMu.Lock()
	defer checksMu.Unlock()
	registered[dependency] = check
}

type readiness struct {
	checks   map[string]Check
	timeout  time.Duration
	draining atomic.Bool
}

func newReadiness() *readiness {
	checksMu.Lock()
	defer checksMu.Unlock()
	return &readiness{checks: maps.Clone(registered), timeout: checkTimeout}
}

func (p *readiness) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != readyPath || r.Method != http.MethodGet && r.Method != http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		if p.draining.Load() {
			response.Error(w, r, http.StatusServiceUnavailable, "SHUTTING_DOWN", "The service is shutting down", nil)
			return
		}
		states, ready := p.run(r.Context())
		if !ready {
			response.JSON(w, http.StatusServiceUnavailable, "A required dependency is unavailable", states, nil)
			return
		}
		response.JSON(w, http.StatusOK, "ready", states, nil)
	})
}

func (p *readiness) run(parent context.Context) (map[string]string, bool) {
	ctx, cancel := context.WithTimeout(parent, p.timeout)
	defer cancel()
	type outcome struct {
		name string
		err  error
	}
	outcomes := make(chan outcome, len(p.checks))
	states := make(map[string]string, len(p.checks))
	for name, check := range p.checks {
		states[name] = "unavailable"
		go func() { outcomes <- outcome{name, check(ctx)} }()
	}
	healthy := 0
	for range p.checks {
		select {
		case got := <-outcomes:
			if got.err != nil {
				log.Printf("[ready] %s: %v", got.name, got.err)
				continue
			}
			states[got.name] = "ok"
			healthy++
		case <-ctx.Done():
			return states, false
		}
	}
	return states, healthy == len(p.checks)
}
