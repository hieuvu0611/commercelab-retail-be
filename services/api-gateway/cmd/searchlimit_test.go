package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/ratelimit"
	"github.com/hieuvu0611/commercelab-retail-be/services/api-gateway/internal/proxy"
)

type unavailableLimiter struct{ ratelimit.Limiter }

func (unavailableLimiter) Consume(context.Context, string) (bool, error) {
	return false, errors.New("redis is down")
}

func searchGateway(t *testing.T, limiter ratelimit.Limiter) http.Handler {
	t.Helper()
	authtest.Configure(t)
	rt := proxy.NewRouter(proxy.DefaultTargetsFromEnv())
	rt.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusOK)
		return rec.Result(), nil
	})
	return NewServer(rt, false, Options{SearchLimit: limiter})
}

func get(handler http.Handler, path, peer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = peer
	req.Header.Set("Origin", "http://shop.example.test")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestSearchIsLimitedPerAddress(t *testing.T) {
	t.Setenv("APP_ENV", "dev")
	gateway := searchGateway(t, ratelimit.NewMemory(60, time.Minute, time.Now))

	for n := 1; n <= 60; n++ {
		if rec := get(gateway, "/api/v1/products?q=bag", "203.0.113.9:1000"); rec.Code != http.StatusOK {
			t.Fatalf("search %d: %d", n, rec.Code)
		}
	}
	rec := get(gateway, "/api/v1/products?q=bag", "203.0.113.9:2000")
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "TOO_MANY_ATTEMPTS") {
		t.Fatalf("61st search: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" || rec.Header().Get("Access-Control-Allow-Origin") == "" {
		t.Fatalf("headers = %v; want Retry-After and CORS", rec.Header())
	}
	if rec := get(gateway, "/api/v1/products?q=bag", "198.51.100.7:1000"); rec.Code != http.StatusOK {
		t.Fatalf("another address: %d", rec.Code)
	}
	if rec := get(gateway, "/api/v1/products", "203.0.113.9:1000"); rec.Code != http.StatusOK {
		t.Fatalf("listing without q: %d", rec.Code)
	}
}

func TestSearchStaysUpWhenTheLimiterFails(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	rec := get(searchGateway(t, unavailableLimiter{}), "/api/v1/products?q=bag", "203.0.113.9:1000")

	if rec.Code != http.StatusOK || !strings.Contains(logged.String(), "search limit") {
		t.Fatalf("status = %d, log = %q", rec.Code, logged.String())
	}
}

func TestSearchLimitSetting(t *testing.T) {
	authtest.Configure(t)
	t.Setenv("APP_ENV", "dev")
	for setting, want := range map[string]int{"": 60, "0": 0, "5": 5} {
		t.Setenv("SEARCH_RATE_LIMIT_PER_MINUTE", setting)
		cfg, err := loadConfig()
		if err != nil || cfg.SearchPerMinute != want {
			t.Fatalf("%q: limit = %d, err = %v; want %d", setting, cfg.SearchPerMinute, err, want)
		}
	}
	t.Setenv("SEARCH_RATE_LIMIT_PER_MINUTE", "often")
	if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "SEARCH_RATE_LIMIT_PER_MINUTE") {
		t.Fatalf("err = %v", err)
	}
	if newSearchLimiter(nil, 60) != nil {
		t.Fatal("without Redis there is no limiter")
	}
}
