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

func signInFrom(srv http.Handler, address, email, password string) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"email":%q,"password":%q}`, email, password)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-For", address)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestPasswordGuessingAcrossAccountsIsLimitedPerAddress(t *testing.T) {
	authtest.Configure(t)
	srv := NewServerFromDeps(Deps{
		Users: newFakeStore(t), Tokens: newFakeTokens(), DBConnected: true,
		RegisterLimit:      ratelimit.NewMemory(100, 15*time.Minute, time.Now),
		SignInAddressLimit: ratelimit.NewMemory(5, 15*time.Minute, time.Now),
	})
	if rec := registerFrom(srv, "198.51.100.1", 1); rec.Code != http.StatusCreated {
		t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
	}
	own := func(address string) *httptest.ResponseRecorder {
		return signInFrom(srv, address, "new-1@example.com", "a-long-enough-password")
	}

	for n := 1; n <= 4; n++ {
		if rec := signInFrom(srv, "203.0.113.9", fmt.Sprintf("guess-%d@example.com", n), "one-common-password"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("guess %d: %d %s", n, rec.Code, rec.Body.String())
		}
	}
	if rec := own("203.0.113.9"); rec.Code != http.StatusOK {
		t.Fatalf("own account before the limit: %d %s", rec.Code, rec.Body.String())
	}
	signInFrom(srv, "203.0.113.9", "guess-5@example.com", "one-common-password")

	rec := signInFrom(srv, "203.0.113.9", "guess-6@example.com", "one-common-password")
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("sixth account: %d %s", rec.Code, rec.Body.String())
	}
	if rec := own("203.0.113.9"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("a successful sign-in must not clear the address count: %d", rec.Code)
	}
	if rec := own("198.51.100.7"); rec.Code != http.StatusOK {
		t.Fatalf("another address: %d %s", rec.Code, rec.Body.String())
	}
}

func TestTheAddressSignInLimitIsOffUnlessConfigured(t *testing.T) {
	for setting, want := range map[string]int{"": 0, "30": 30} {
		t.Setenv("APP_ENV", "dev")
		t.Setenv("AUTH_LOGIN_ADDRESS_LIMIT", setting)
		cfg, err := loadConfig()
		if err != nil || cfg.SignInAddressLimit != want {
			t.Fatalf("%q: limit = %d, err = %v", setting, cfg.SignInAddressLimit, err)
		}
	}
}
