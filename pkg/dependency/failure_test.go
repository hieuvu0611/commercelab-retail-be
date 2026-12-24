package dependency

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWriteFailureSeparatesAnUnavailableStoreFromOtherFailures(t *testing.T) {
	for want, err := range map[int]error{
		http.StatusServiceUnavailable:  fmt.Errorf("list: %w", context.DeadlineExceeded),
		http.StatusInternalServerError: errors.New("unexpected column"),
	} {
		rec := httptest.NewRecorder()
		WriteFailure(rec, httptest.NewRequest(http.MethodGet, "/", nil), err, "Failed to list")
		if rec.Code != want {
			t.Errorf("%v: %d, want %d", err, rec.Code, want)
		}
	}
}
