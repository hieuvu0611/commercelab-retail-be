package lab

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

const tokenHeader = "X-Internal-Token"

type imageJobPayload struct {
	Width        int `json:"width"`
	Height       int `json:"height"`
	TargetWidth  int `json:"targetWidth"`
	TargetHeight int `json:"targetHeight"`
	Count        int `json:"count"`
}

type aggregateJobPayload struct {
	Items int    `json:"items"`
	Mode  string `json:"mode"`
}

func NewHandler(internalToken string, store *Store, queue Queue) http.Handler {
	mux := http.NewServeMux()
	auth := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if subtle.ConstantTimeCompare([]byte(r.Header.Get(tokenHeader)), []byte(internalToken)) != 1 {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "INTERNAL_AUTH_REQUIRED", "message": "valid X-Internal-Token required"})
				return
			}
			next(w, r)
		}
	}

	mux.HandleFunc("POST /api/v1/lab/image-jobs", auth(func(w http.ResponseWriter, r *http.Request) {
		var body imageJobPayload
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "VALIDATION_FAILED", "message": "invalid JSON payload"})
			return
		}
		if body.Count == 0 {
			body.Count = 1
		}
		if body.Width <= 0 || body.Height <= 0 || body.Width > MaxImageDim || body.Height > MaxImageDim ||
			body.TargetWidth <= 0 || body.TargetHeight <= 0 || body.TargetWidth > MaxImageDim || body.TargetHeight > MaxImageDim ||
			body.Count < 1 || body.Count > MaxImageCount {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "VALIDATION_FAILED", "message": "dimensions must be 1..2048 and count 1..10"})
			return
		}
		enqueue(w, r, queue, JobRequest{
			ID: NewJobID(), Kind: JobKindImage,
			Width: body.Width, Height: body.Height,
			TargetWidth: body.TargetWidth, TargetHeight: body.TargetHeight, Count: body.Count,
		})
	}))

	mux.HandleFunc("POST /api/v1/lab/aggregate-jobs", auth(func(w http.ResponseWriter, r *http.Request) {
		var body aggregateJobPayload
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "VALIDATION_FAILED", "message": "invalid JSON payload"})
			return
		}
		if body.Mode == "" {
			body.Mode = ModeStream
		}
		if body.Items <= 0 || body.Items > MaxAggregateItems || (body.Mode != ModeStream && body.Mode != ModeBuffered) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "VALIDATION_FAILED", "message": "items must be 1..5000000 and mode stream or buffered"})
			return
		}
		enqueue(w, r, queue, JobRequest{ID: NewJobID(), Kind: JobKindAggregate, Items: body.Items, Mode: body.Mode})
	}))

	mux.HandleFunc("GET /api/v1/lab/jobs/{id}", auth(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.PathValue("id"))
		record, ok := store.Get(id)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "NOT_FOUND", "message": "job not found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": record})
	}))

	mux.HandleFunc("GET /api/v1/lab/stats", auth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"data": queue.Stats()})
	}))

	return mux
}

func enqueue(w http.ResponseWriter, r *http.Request, queue Queue, job JobRequest) {
	if err := queue.Enqueue(r.Context(), job); err != nil {
		if errors.Is(err, ErrQueueFull) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "QUEUE_FULL", "message": "workload queue is at capacity"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "INTERNAL_ERROR", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"data": map[string]string{"jobId": job.ID, "status": StatusQueued},
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
