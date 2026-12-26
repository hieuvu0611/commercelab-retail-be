package instance

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func serve(t *testing.T, env map[string]string, path string) *httptest.ResponseRecorder {
	t.Helper()
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	handler := Wrap(next, "10.0.0.5:8081", func(name string) string { return env[name] })
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	return recorder
}

func TestEveryResponseNamesTheInstanceThatHandledItWhenEnabled(t *testing.T) {
	env := map[string]string{"SERVICE_NAME": "catalog", "APP_VERSION": "v7", "EXPOSE_INSTANCE_HEADERS": "true"}

	got := serve(t, env, "/api/v1/products")

	header := got.Header().Get(Header)
	for _, want := range []string{"service=catalog", "address=10.0.0.5:8081", "version=v7", "instance="} {
		if !strings.Contains(header, want) {
			t.Errorf("header %q does not contain %q", header, want)
		}
	}
	if got.Code != http.StatusTeapot {
		t.Fatalf("status = %d", got.Code)
	}
}

func TestAddressesStayPrivateUnlessExposureIsSwitchedOn(t *testing.T) {
	if header := serve(t, map[string]string{"SERVICE_NAME": "catalog"}, "/x").Header().Get(Header); header != "" {
		t.Fatalf("header = %q", header)
	}
}

func TestTheInstanceEndpointDescribesTheRunningBinary(t *testing.T) {
	got := serve(t, map[string]string{"SERVICE_NAME": "catalog", "APP_VERSION": "v7"}, Path)

	var identity Identity
	if err := json.Unmarshal(got.Body.Bytes(), &identity); err != nil {
		t.Fatal(err)
	}
	if identity.Service != "catalog" || identity.Version != "v7" || identity.Address != "10.0.0.5:8081" || identity.StartedAt.IsZero() {
		t.Fatalf("identity = %+v", identity)
	}
}
