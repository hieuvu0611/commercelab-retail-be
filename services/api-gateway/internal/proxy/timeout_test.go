package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSlowUpstreamHeadersAnswerGatewayTimeout(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer upstream.Close()
	defer close(release)
	router := NewRouter(ServiceTargets{Order: upstream.URL})
	router.Transport = NewTransport(50 * time.Millisecond)

	rec := httptest.NewRecorder()
	started := time.Now()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil))
	if rec.Code != http.StatusGatewayTimeout || !strings.Contains(rec.Body.String(), "UPSTREAM_TIMEOUT") || time.Since(started) > time.Second {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
}

func TestSlowStreamedBodyIsNotCut(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.(http.Flusher).Flush()
		time.Sleep(100 * time.Millisecond)
		_, _ = w.Write([]byte("late"))
	}))
	defer upstream.Close()
	router := NewRouter(ServiceTargets{Order: upstream.URL})
	router.Transport = NewTransport(50 * time.Millisecond)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "late" {
		t.Fatalf("status = %d body = %q", rec.Code, rec.Body.String())
	}
}

func TestUnreachableUpstreamStaysBadGateway(t *testing.T) {
	upstream := httptest.NewServer(http.NotFoundHandler())
	upstream.Close()
	rec := httptest.NewRecorder()
	NewRouter(ServiceTargets{Order: upstream.URL}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d", rec.Code)
	}
}
