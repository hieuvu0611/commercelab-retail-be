package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/repository"
)

type staffByRole map[string][]string

func (s staffByRole) ActiveEmail(_ context.Context, userID string) (string, error) {
	if userID != "user-lan" {
		return "", repository.ErrUserNotFound
	}
	return "lan@example.com", nil
}

func (s staffByRole) ActiveUserIDsByRole(_ context.Context, role string) ([]string, error) {
	return s[role], nil
}

func TestStaffByRoleIsOnlyForInternalServices(t *testing.T) {
	if err := internalauth.Configure("internal-test-secret"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(internalauth.Reset)
	srv := NewServerFromDeps(Deps{Staff: staffByRole{"OPS_MGR": {"staff-ops"}}})
	get := func(role, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/users/internal/by-role/"+role, nil)
		if token != "" {
			req.Header.Set(internalauth.Header, token)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	if rec := get("OPS_MGR", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("without token = %d", rec.Code)
	}
	if rec := get("OPS_MGR", "internal-test-secret"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"data":["staff-ops"]`) {
		t.Fatalf("by role = %d %s", rec.Code, rec.Body.String())
	}
	if rec := get("SUPPORT_LEAD", "internal-test-secret"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"data":[]`) {
		t.Fatalf("empty role = %d %s", rec.Code, rec.Body.String())
	}
}
