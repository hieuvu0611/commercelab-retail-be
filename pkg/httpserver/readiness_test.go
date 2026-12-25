package httpserver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func ready(t *testing.T, checks map[string]Check, draining bool) (int, string) {
	t.Helper()
	probe := &readiness{checks: checks, timeout: 50 * time.Millisecond}
	probe.draining.Store(draining)
	handler := probe.wrap(http.NotFoundHandler())
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, readyPath, nil))
	return rec.Code, rec.Body.String()
}

func TestReadyReportsEachDependency(t *testing.T) {
	ok := func(context.Context) error { return nil }
	down := func(context.Context) error { return errors.New("password=secret refused") }
	if status, _ := ready(t, map[string]Check{"postgres": ok}, false); status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	status, body := ready(t, map[string]Check{"postgres": ok, "redis": down}, false)
	if status != http.StatusServiceUnavailable || !strings.Contains(body, `"redis":"unavailable"`) || strings.Contains(body, "secret") {
		t.Fatalf("status = %d body = %s", status, body)
	}
}

func TestReadyTimesOutAHangingDependency(t *testing.T) {
	hanging := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	stuck := func(context.Context) error { time.Sleep(time.Second); return nil }
	for _, check := range []Check{hanging, stuck} {
		started := time.Now()
		status, _ := ready(t, map[string]Check{"mongo": check}, false)
		if status != http.StatusServiceUnavailable || time.Since(started) > 500*time.Millisecond {
			t.Fatalf("status = %d after %s", status, time.Since(started))
		}
	}
}

func TestReadyFailsWhileDraining(t *testing.T) {
	if status, _ := ready(t, nil, true); status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", status)
	}
}

func TestOtherPathsReachTheService(t *testing.T) {
	probe := &readiness{}
	rec := httptest.NewRecorder()
	probe.wrap(http.NotFoundHandler()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rec.Code)
	}
}
