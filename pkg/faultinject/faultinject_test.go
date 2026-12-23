package faultinject

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const token = "test-internal-token-0123456789abcdef"

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func enabled(t *testing.T) (http.Handler, *Injector) {
	t.Helper()
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	handler, injector, err := Wrap(next, env(map[string]string{enabledEnv: "true", tokenEnv: token, appEnv: "staging"}))
	if err != nil || injector == nil {
		t.Fatalf("wrap: %v", err)
	}
	return handler, injector
}

func call(h http.Handler, method, path, secret, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set(tokenHeader, secret)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestDisabledByDefaultLeavesTheHandlerUntouched(t *testing.T) {
	next := http.NotFoundHandler()
	handler, injector, err := Wrap(next, env(nil))
	if err != nil || injector != nil {
		t.Fatalf("injector %v err %v", injector, err)
	}
	if got := call(handler, http.MethodPost, Path, token, `{"kind":"errors"}`).Code; got != http.StatusNotFound {
		t.Fatalf("status %d", got)
	}
}

func TestRefusesToStartOutsideDevAndStagingOrWithoutToken(t *testing.T) {
	for name, values := range map[string]map[string]string{
		"production":          {enabledEnv: "true", tokenEnv: token, appEnv: "production"},
		"prod":                {enabledEnv: "true", tokenEnv: token, appEnv: "prod"},
		"unset environment":   {enabledEnv: "true", tokenEnv: token},
		"unknown environment": {enabledEnv: "true", tokenEnv: token, appEnv: "qa"},
		"no token":            {enabledEnv: "true", appEnv: "staging"},
	} {
		if _, _, err := Wrap(http.NotFoundHandler(), env(values)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestStartsInDevAndStaging(t *testing.T) {
	for _, name := range []string{"dev", "staging", "Staging"} {
		values := map[string]string{enabledEnv: "true", tokenEnv: token, appEnv: name}
		if _, injector, err := Wrap(http.NotFoundHandler(), env(values)); err != nil || injector == nil {
			t.Errorf("%s: injector %v err %v", name, injector, err)
		}
	}
}

func TestControlRouteNeedsTheInternalToken(t *testing.T) {
	handler, _ := enabled(t)
	if got := call(handler, http.MethodPost, Path, "wrong", `{"kind":"errors","magnitude":100,"durationSeconds":5}`).Code; got != http.StatusUnauthorized {
		t.Fatalf("status %d", got)
	}
}

func TestRejectsRequestsOutsideTheCaps(t *testing.T) {
	handler, _ := enabled(t)
	for _, body := range []string{
		`{"kind":"memory","magnitude":4096,"durationSeconds":5}`,
		`{"kind":"cpu","magnitude":64,"durationSeconds":5}`,
		`{"kind":"latency","magnitude":100,"durationSeconds":600}`,
		`{"kind":"errors","magnitude":0,"durationSeconds":5}`,
		`{"kind":"disk","magnitude":1,"durationSeconds":5}`,
		`not json`,
	} {
		if got := call(handler, http.MethodPost, Path, token, body).Code; got != http.StatusBadRequest {
			t.Errorf("%s: status %d", body, got)
		}
	}
}

func TestErrorFaultExpiresAndSparesHealth(t *testing.T) {
	handler, injector := enabled(t)
	now := time.Unix(1000, 0)
	injector.now = func() time.Time { return now }
	call(handler, http.MethodPost, Path, token, `{"kind":"errors","magnitude":100,"durationSeconds":5}`)

	if got := call(handler, http.MethodGet, "/api/v1/products", "", "").Code; got != http.StatusInternalServerError {
		t.Fatalf("during fault: %d", got)
	}
	if got := call(handler, http.MethodGet, "/health", "", "").Code; got != http.StatusOK {
		t.Fatalf("health: %d", got)
	}
	now = now.Add(6 * time.Second)
	if got := call(handler, http.MethodGet, "/api/v1/products", "", "").Code; got != http.StatusOK {
		t.Fatalf("after expiry: %d", got)
	}
}

func TestResetClearsFaultsAndStatusReportsProcessStart(t *testing.T) {
	handler, _ := enabled(t)
	call(handler, http.MethodPost, Path, token, `{"kind":"errors","magnitude":100,"durationSeconds":30}`)
	call(handler, http.MethodPost, Path, token, `{"kind":"reset"}`)
	if got := call(handler, http.MethodGet, "/x", "", "").Code; got != http.StatusOK {
		t.Fatalf("after reset: %d", got)
	}
	status := call(handler, http.MethodGet, Path, token, "")
	if status.Code != http.StatusOK || !strings.Contains(status.Body.String(), `"startedAt"`) {
		t.Fatalf("status %d %s", status.Code, status.Body.String())
	}
}

func TestLatencyFaultDelaysRequests(t *testing.T) {
	handler, _ := enabled(t)
	call(handler, http.MethodPost, Path, token, `{"kind":"latency","magnitude":50,"durationSeconds":5}`)
	started := time.Now()
	call(handler, http.MethodGet, "/x", "", "")
	if elapsed := time.Since(started); elapsed < 50*time.Millisecond {
		t.Fatalf("elapsed %s", elapsed)
	}
}

func TestCrashExitsAfterAnswering(t *testing.T) {
	handler, injector := enabled(t)
	exited := make(chan int, 1)
	injector.exit = func(code int) { exited <- code }
	if got := call(handler, http.MethodPost, Path, token, `{"kind":"crash"}`).Code; got != http.StatusAccepted {
		t.Fatalf("status %d", got)
	}
	select {
	case code := <-exited:
		if code == 0 {
			t.Fatal("a crash must exit non-zero")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("did not exit")
	}
}

func TestMemoryFaultHoldsAndReleases(t *testing.T) {
	handler, injector := enabled(t)
	call(handler, http.MethodPost, Path, token, `{"kind":"memory","magnitude":4,"durationSeconds":30}`)
	waitFor(t, func() bool { return injector.heldBytes() == 4<<20 })
	call(handler, http.MethodPost, Path, token, `{"kind":"reset"}`)
	waitFor(t, func() bool { return injector.heldBytes() == 0 })
}

func waitFor(t *testing.T, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
	}
}
