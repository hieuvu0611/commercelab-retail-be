package middleware

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/telemetry"
)

func TestChainRecoversPanicWithCorrelationID(t *testing.T) {
	handler := Chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("secret detail") }))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Correlation-ID", "request-123")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	var body response.ErrorResponse
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != 500 || body.Code != "INTERNAL_ERROR" || body.Message != "Internal server error" || body.CorrelationID != "request-123" {
		t.Fatalf("unexpected error response: status=%d body=%+v", w.Code, body)
	}
}

func TestRecoveryAbortsAfterResponseIsCommitted(t *testing.T) {
	handler := Chain(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("partial"))
		panic("unexpected error")
	}))
	w := httptest.NewRecorder()
	defer func() {
		if got := recover(); got != http.ErrAbortHandler {
			t.Fatalf("expected aborted response, got %v", got)
		}
		if w.Body.String() != "partial" {
			t.Fatalf("unexpected body: %s", w.Body.String())
		}
	}()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
}

func TestCorrelationIDReplacesInvalidHeader(t *testing.T) {
	handler := Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Correlation-ID") == "invalid value" || r.Header.Get("X-Correlation-ID") == "" {
			t.Error("invalid correlation ID was not replaced")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Correlation-ID", "invalid value")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Header().Get("X-Correlation-ID") != req.Header.Get("X-Correlation-ID") {
		t.Error("response and request correlation IDs differ")
	}
}

func TestCorrelationIDIsAvailableInTheRequestContext(t *testing.T) {
	var got string
	h := CorrelationID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = CorrelationIDFrom(r.Context()) }))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Correlation-ID", "abc-123")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if got != "abc-123" {
		t.Fatalf("context correlation id = %q", got)
	}
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got == "" || got != rec.Header().Get("X-Correlation-ID") {
		t.Fatalf("generated id %q does not match header %q", got, rec.Header().Get("X-Correlation-ID"))
	}
}

func TestAccessLogIncludesCorrelationIDAndSkipsHealthyProbes(t *testing.T) {
	var buf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prevOut)

	handler := Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/boom" {
			w.WriteHeader(http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))

	healthReq := httptest.NewRequest(http.MethodGet, "/health", nil)
	healthReq.Header.Set("X-Correlation-ID", "probe-1")
	handler.ServeHTTP(httptest.NewRecorder(), healthReq)
	if buf.Len() != 0 {
		t.Fatalf("expected healthy /health probe to be skipped, got %q", buf.String())
	}

	req := httptest.NewRequest(http.MethodPost, "/boom?token=secret", nil)
	req.Header.Set("X-Correlation-ID", "trace-stg-42")
	handler.ServeHTTP(httptest.NewRecorder(), req)
	logged := buf.String()
	if !strings.Contains(logged, "correlationId=trace-stg-42") || !strings.Contains(logged, "status=409") || !strings.Contains(logged, "path=/boom") {
		t.Fatalf("expected structured access log line, got %q", logged)
	}
	if strings.Contains(logged, "secret") {
		t.Fatalf("expected query params to be omitted from access log, got %q", logged)
	}
}

func TestAccessLogAndRecoveryRedactPII(t *testing.T) {
	var buf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prevOut)

	handler := Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "panic") {
			panic(`lookup failed email=lan@example.com phone=0901234567 address="123 Le Loi"`)
		}
		w.WriteHeader(http.StatusNotFound)
	}))

	req1 := httptest.NewRequest(http.MethodGet, "/api/v1/users/lan@example.com/0901234567", nil)
	req1.Header.Set("X-Correlation-ID", "trace-pii-1")
	handler.ServeHTTP(httptest.NewRecorder(), req1)

	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/panic", nil)
	req2.Header.Set("X-Correlation-ID", "trace-pii-2")
	handler.ServeHTTP(httptest.NewRecorder(), req2)

	logged := buf.String()
	for _, secret := range []string{"lan@example.com", "0901234567", "123 Le Loi"} {
		if strings.Contains(logged, secret) {
			t.Fatalf("middleware log leaked %q: %s", secret, logged)
		}
	}
	if !strings.Contains(logged, "l***@example.com") || !strings.Contains(logged, "***67") {
		t.Fatalf("expected masked PII in logs: %s", logged)
	}
}

func TestTraceparentPropagationAccessLogTraceIDAndMetrics(t *testing.T) {
	t.Setenv("APP_ENV", "dev")
	var buf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prevOut)

	var seenTraceID string
	handler := Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenTraceID = telemetry.TraceIDFrom(r.Context())
		w.WriteHeader(http.StatusCreated)
	}))

	incoming := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	req := httptest.NewRequest(http.MethodPost, "/api/v1/orders/O-77", nil)
	req.Header.Set("traceparent", incoming)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if seenTraceID != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("context traceId = %q", seenTraceID)
	}
	respTP := rec.Header().Get("traceparent")
	sc, ok := telemetry.ParseTraceparent(respTP)
	if !ok || sc.TraceID != seenTraceID || sc.SpanID == "00f067aa0ba902b7" {
		t.Fatalf("unexpected response traceparent %q", respTP)
	}
	if !strings.Contains(buf.String(), "traceId=4bf92f3577b34da6a3ce929d0e0e4736") {
		t.Fatalf("expected traceId in access log, got %q", buf.String())
	}
	if !strings.Contains(rec.Header().Get("Access-Control-Allow-Headers"), "traceparent") {
		t.Fatalf("expected traceparent in CORS allow headers, got %q", rec.Header().Get("Access-Control-Allow-Headers"))
	}

	buf.Reset()
	metricsReq := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	handler.ServeHTTP(httptest.NewRecorder(), metricsReq)
	if buf.Len() != 0 {
		t.Fatalf("expected healthy /metrics scrape to be skipped from access log, got %q", buf.String())
	}
}

func TestCORSAllowsOnlyConfiguredOrigins(t *testing.T) {
	tests := []struct {
		name, allowed, appEnv, origin, wantOrigin, wantVary string
	}{
		{"listed origin is echoed", "http://localhost:3000, http://localhost:3100", "production", "http://localhost:3100", "http://localhost:3100", "Origin"},
		{"unlisted origin gets nothing", "http://localhost:3000", "dev", "http://evil.test", "", "Origin"},
		{"unset list in dev allows any", "", "dev", "http://evil.test", "*", ""},
		{"unset list in staging allows any", "", "staging", "http://evil.test", "*", ""},
		{"unset list in production allows none", "", "production", "http://evil.test", "", ""},
		{"unset list without environment allows none", "", "", "http://evil.test", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("CORS_ALLOWED_ORIGINS", tt.allowed)
			t.Setenv("APP_ENV", tt.appEnv)
			handler := CORS(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			for _, method := range []string{http.MethodGet, http.MethodOptions} {
				req := httptest.NewRequest(method, "/x", nil)
				req.Header.Set("Origin", tt.origin)
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)

				wantStatus := http.StatusOK
				if method == http.MethodOptions {
					wantStatus = http.StatusNoContent
				}
				if rec.Code != wantStatus {
					t.Errorf("%s status = %d, want %d", method, rec.Code, wantStatus)
				}
				if got := rec.Header().Get("Access-Control-Allow-Origin"); got != tt.wantOrigin {
					t.Errorf("%s allow-origin = %q, want %q", method, got, tt.wantOrigin)
				}
				if got := rec.Header().Get("Vary"); got != tt.wantVary {
					t.Errorf("%s vary = %q, want %q", method, got, tt.wantVary)
				}
			}
		})
	}
}
