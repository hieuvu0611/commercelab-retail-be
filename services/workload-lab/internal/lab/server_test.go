package lab

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func doJSON(t *testing.T, handler http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-Internal-Token", token)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestRequiresInternalToken(t *testing.T) {
	store := NewStore(16)
	queue := NewLocalQueue(4, 1, store, DefaultExecute)
	t.Cleanup(queue.Close)
	handler := NewHandler("secret-token", store, queue)

	rec := doJSON(t, handler, http.MethodPost, "/api/v1/lab/image-jobs", "", map[string]any{
		"width": 64, "height": 64, "targetWidth": 32, "targetHeight": 32, "count": 1,
	})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d, want 401", rec.Code)
	}

	rec = doJSON(t, handler, http.MethodGet, "/api/v1/lab/stats", "wrong", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token status = %d, want 401", rec.Code)
	}
}

func TestValidationRejectsOutOfBoundsRequests(t *testing.T) {
	store := NewStore(16)
	queue := NewLocalQueue(4, 1, store, DefaultExecute)
	t.Cleanup(queue.Close)
	handler := NewHandler("secret-token", store, queue)

	rec := doJSON(t, handler, http.MethodPost, "/api/v1/lab/image-jobs", "secret-token", map[string]any{
		"width": 4096, "height": 64, "targetWidth": 32, "targetHeight": 32, "count": 1,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized width status = %d, want 400", rec.Code)
	}

	rec = doJSON(t, handler, http.MethodPost, "/api/v1/lab/aggregate-jobs", "secret-token", map[string]any{
		"items": 100, "mode": "bad-mode",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown mode status = %d, want 400", rec.Code)
	}
}

func TestQueueBackpressureReturns503(t *testing.T) {
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	store := NewStore(16)
	queue := NewLocalQueue(1, 1, store, func(ctx context.Context, job JobRequest) error {
		started <- struct{}{}
		<-release
		return nil
	})
	t.Cleanup(queue.Close)
	handler := NewHandler("secret-token", store, queue)

	payload := map[string]any{"items": 100, "mode": ModeStream}
	first := doJSON(t, handler, http.MethodPost, "/api/v1/lab/aggregate-jobs", "secret-token", payload)
	if first.Code != http.StatusAccepted {
		t.Fatalf("first status = %d, want 202 (%s)", first.Code, first.Body.String())
	}
	<-started

	second := doJSON(t, handler, http.MethodPost, "/api/v1/lab/aggregate-jobs", "secret-token", payload)
	if second.Code != http.StatusAccepted {
		t.Fatalf("second status = %d, want 202 (%s)", second.Code, second.Body.String())
	}

	third := doJSON(t, handler, http.MethodPost, "/api/v1/lab/aggregate-jobs", "secret-token", payload)
	if third.Code != http.StatusServiceUnavailable {
		t.Fatalf("third status = %d, want 503 (%s)", third.Code, third.Body.String())
	}
	var errResp map[string]any
	if err := json.Unmarshal(third.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("unmarshal 503: %v", err)
	}
	if errResp["code"] != "QUEUE_FULL" {
		t.Fatalf("503 code = %v, want QUEUE_FULL", errResp["code"])
	}

	close(release)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		stats := queue.Stats()
		if stats.Completed == 2 && stats.Rejected == 1 && stats.Active == 0 && stats.Queued == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("queue did not drain cleanly: %+v", queue.Stats())
}

func TestJobStatusLifecycle(t *testing.T) {
	store := NewStore(16)
	queue := NewLocalQueue(4, 1, store, DefaultExecute)
	t.Cleanup(queue.Close)
	handler := NewHandler("secret-token", store, queue)

	rec := doJSON(t, handler, http.MethodPost, "/api/v1/lab/aggregate-jobs", "secret-token", map[string]any{
		"items": 500, "mode": ModeStream,
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("enqueue status = %d, want 202", rec.Code)
	}
	var reply struct {
		Data struct {
			JobID string `json:"jobId"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
		t.Fatalf("unmarshal reply: %v", err)
	}
	if reply.Data.JobID == "" {
		t.Fatal("expected non-empty jobId")
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		statusRec := doJSON(t, handler, http.MethodGet, "/api/v1/lab/jobs/"+reply.Data.JobID, "secret-token", nil)
		if statusRec.Code != http.StatusOK {
			t.Fatalf("job lookup status = %d, want 200", statusRec.Code)
		}
		var detail struct {
			Data JobRecord `json:"data"`
		}
		_ = json.Unmarshal(statusRec.Body.Bytes(), &detail)
		if detail.Data.Status == StatusDone {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("job did not reach DONE in time")
}
