package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/ratelimit"
)

func limitedServer(t *testing.T, register, refresh ratelimit.Limiter) http.Handler {
	t.Helper()
	return NewServerFromDeps(Deps{
		Users: newFakeStore(t), Tokens: newFakeTokens(), DBConnected: true,
		RegisterLimit: register, RefreshLimit: refresh,
	})
}

func registerFrom(srv http.Handler, address string, n int) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"email":"new-%d@example.com","password":"a-long-enough-password","fullName":"New"}`, n)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-For", address)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestSignUpIsLimitedPerAddress(t *testing.T) {
	authtest.Configure(t)
	srv := limitedServer(t, ratelimit.NewMemory(20, 15*time.Minute, time.Now), nil)

	for n := 1; n <= 20; n++ {
		if rec := registerFrom(srv, "203.0.113.9", n); rec.Code != http.StatusCreated {
			t.Fatalf("sign-up %d: %d %s", n, rec.Code, rec.Body.String())
		}
	}
	rec := registerFrom(srv, "203.0.113.9", 21)
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "TOO_MANY_ATTEMPTS") {
		t.Fatalf("21st sign-up: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("Retry-After is missing")
	}
	if rec := registerFrom(srv, "198.51.100.7", 22); rec.Code != http.StatusCreated {
		t.Fatalf("another address: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSessionRefreshIsLimitedPerAccount(t *testing.T) {
	authtest.Configure(t)
	srv := limitedServer(t, nil, ratelimit.NewMemory(refreshLimit, ratelimit.Window, time.Now))
	current := loginAs(t, srv)

	for n := 1; n <= 60; n++ {
		rec := refreshWith(t, srv, "/api/v1/auth/refresh", current.RefreshToken)
		if rec.Code != http.StatusOK {
			t.Fatalf("refresh %d: %d %s", n, rec.Code, rec.Body.String())
		}
		current = decodePair(t, rec)
	}
	rec := refreshWith(t, srv, "/api/v1/auth/refresh", current.RefreshToken)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("61st refresh: %d %s", rec.Code, rec.Body.String())
	}
}

func TestLimiterOutageRefusesSignUpAndAllowsRefresh(t *testing.T) {
	authtest.Configure(t)
	srv := limitedServer(t, brokenLimiter{}, brokenLimiter{})

	if rec := registerFrom(srv, "203.0.113.9", 1); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("sign-up: %d %s; want 503", rec.Code, rec.Body.String())
	}
	current := loginAs(t, srv)
	if rec := refreshWith(t, srv, "/api/v1/auth/refresh", current.RefreshToken); rec.Code != http.StatusOK {
		t.Fatalf("refresh: %d %s; want 200", rec.Code, rec.Body.String())
	}
}

func TestSignUpLimitSetting(t *testing.T) {
	authtest.Configure(t)
	tests := []struct {
		setting string
		want    int
		wantErr bool
	}{
		{"", 20, false},
		{"0", 0, false},
		{"7", 7, false},
		{"-1", 0, true},
		{"many", 0, true},
	}
	for _, tc := range tests {
		t.Setenv("APP_ENV", "dev")
		t.Setenv("AUTH_REGISTER_LIMIT", tc.setting)
		t.Setenv("MFA_ENCRYPTION_KEY", strings.Repeat("k", minMFAKeyBytes))
		cfg, err := loadConfig()
		if tc.wantErr {
			if err == nil || !strings.Contains(err.Error(), "AUTH_REGISTER_LIMIT") {
				t.Fatalf("%q: err = %v", tc.setting, err)
			}
			continue
		}
		if err != nil || cfg.RegisterLimit != tc.want {
			t.Fatalf("%q: limit = %d, err = %v; want %d", tc.setting, cfg.RegisterLimit, err, tc.want)
		}
	}
	if newLimiter(nil, 0, ratelimit.Window) != nil {
		t.Fatal("a limit of 0 must disable the limiter")
	}
}
