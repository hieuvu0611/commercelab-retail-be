package main

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/ratelimit"
	"github.com/hieuvu0611/commercelab-retail-be/services/api-gateway/internal/proxy"
)

type orderGatewayFixture struct {
	handler  http.Handler
	token    string
	upstream []string
}

func newOrderGateway(t *testing.T, limiter ratelimit.Limiter) *orderGatewayFixture {
	t.Helper()
	authtest.Configure(t)
	token, err := auth.SignAccessToken(auth.Identity{UserID: "user-lan", Roles: []string{"CUSTOMER"}})
	if err != nil {
		t.Fatal(err)
	}
	f := &orderGatewayFixture{token: token}
	rt := proxy.NewRouter(proxy.DefaultTargetsFromEnv())
	rt.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		f.upstream = append(f.upstream, r.Method+" "+r.URL.Path)
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusOK)
		return rec.Result(), nil
	})
	f.handler = NewServer(rt, false, Options{OrderLimit: limiter})
	return f
}

func (f *orderGatewayFixture) call(method, path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(`{}`))
	req.Header.Set("Origin", "http://shop.example.test")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func TestOrderPlacementIsCappedForTheWholeShop(t *testing.T) {
	t.Setenv("APP_ENV", "dev")
	f := newOrderGateway(t, ratelimit.NewMemory(2, time.Minute, time.Now))

	for range 3 {
		if rec := f.call(http.MethodPost, "/api/v1/orders", ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous: %d; want 401", rec.Code)
		}
	}
	for n := 1; n <= 2; n++ {
		if rec := f.call(http.MethodPost, "/api/v1/orders", f.token); rec.Code != http.StatusOK {
			t.Fatalf("order %d: %d %s", n, rec.Code, rec.Body.String())
		}
	}
	reached := len(f.upstream)
	rec := f.call(http.MethodPost, "/api/v1/orders", f.token)
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "ORDER_ADMISSION_LIMIT") {
		t.Fatalf("third order: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" || rec.Header().Get("Access-Control-Allow-Origin") == "" {
		t.Fatalf("headers = %v; want Retry-After and CORS", rec.Header())
	}
	if len(f.upstream) != reached {
		t.Fatalf("the refused order reached the service: %v", f.upstream)
	}
	for _, call := range [][2]string{
		{http.MethodGet, "/api/v1/orders"},
		{http.MethodPost, "/api/v1/orders/O-1/cancel"},
		{http.MethodPost, "/api/v1/payments"},
	} {
		if rec := f.call(call[0], call[1], f.token); rec.Code != http.StatusOK {
			t.Fatalf("%s %s: %d", call[0], call[1], rec.Code)
		}
	}
}

func TestOrderPlacementStaysUpWhenTheLimiterFails(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	f := newOrderGateway(t, unavailableLimiter{})

	rec := f.call(http.MethodPost, "/api/v1/orders", f.token)

	if rec.Code != http.StatusOK || !strings.Contains(logged.String(), "order admission limit") {
		t.Fatalf("status = %d, log = %q", rec.Code, logged.String())
	}
}

func TestOrderAdmissionSetting(t *testing.T) {
	authtest.Configure(t)
	t.Setenv("APP_ENV", "dev")
	for setting, want := range map[string]int{"": 120, "0": 0, "5": 5} {
		t.Setenv("ORDER_ADMISSION_PER_MINUTE", setting)
		cfg, err := loadConfig()
		if err != nil || cfg.OrdersPerMinute != want {
			t.Fatalf("%q: limit = %d, err = %v; want %d", setting, cfg.OrdersPerMinute, err, want)
		}
	}
	if newOrderLimiter(nil, 120) != nil {
		t.Fatal("without Redis there is no limiter")
	}
}
