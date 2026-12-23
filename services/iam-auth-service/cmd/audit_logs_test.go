package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/repository"
)

type fakeAuditLog struct {
	filter  repository.AuditFilter
	records []repository.AuditRecord
	total   int
	err     error
}

func (f *fakeAuditLog) ListAuditRecords(_ context.Context, filter repository.AuditFilter) ([]repository.AuditRecord, int, error) {
	f.filter = filter
	return f.records, f.total, f.err
}

func getAuditLogs(t *testing.T, log *fakeAuditLog, role, query string) *httptest.ResponseRecorder {
	t.Helper()
	srv := NewServerFromDeps(Deps{Users: newFakeStore(t), Tokens: newFakeTokens(), AuditLog: log, DBConnected: true})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/audit-logs"+query, nil)
	token, err := auth.SignAccessToken(auth.Identity{UserID: "staff-1", Roles: []string{role}})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestAuditLogsAreReadableByLeadsAndAdministratorsOnly(t *testing.T) {
	authtest.Configure(t)
	for _, role := range []string{"SUPPORT_LEAD", "WAREHOUSE_MGR", "FINANCE_MGR", "OPS_MGR", "ACCESS_ADMIN"} {
		if rec := getAuditLogs(t, &fakeAuditLog{}, role, ""); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", role, rec.Code, rec.Body.String())
		}
	}
	for _, role := range []string{"CUSTOMER", "SUPPORT_AGENT", "WAREHOUSE_STAFF"} {
		if rec := getAuditLogs(t, &fakeAuditLog{}, role, ""); rec.Code != http.StatusForbidden {
			t.Fatalf("%s: %d; want 403", role, rec.Code)
		}
	}
}

func TestAuditLogsPassFiltersAndPageToTheStore(t *testing.T) {
	authtest.Configure(t)
	log := &fakeAuditLog{total: 51}

	rec := getAuditLogs(t, log, "ACCESS_ADMIN",
		"?actorId=user-lan&event=LOGIN_SUCCESS&from=2026-12-01T00:00:00%2B07:00&to=2026-12-02T00:00:00Z&page=3&limit=10")

	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	from := time.Date(2026, 11, 30, 17, 0, 0, 0, time.UTC)
	to := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	got := log.filter
	if got.ActorID != "user-lan" || got.Event != "LOGIN_SUCCESS" || got.Limit != 10 || got.Offset != 20 ||
		got.From == nil || !got.From.Equal(from) || got.To == nil || !got.To.Equal(to) {
		t.Fatalf("filter = %+v", got)
	}
	if !strings.Contains(rec.Body.String(), `"metadata":{"total":51,"page":3,"pageCount":6,"limit":10`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestAuditLogsDefaultToTheFirstPageOfTwentyFive(t *testing.T) {
	authtest.Configure(t)
	log := &fakeAuditLog{}
	getAuditLogs(t, log, "ACCESS_ADMIN", "")
	if log.filter.Limit != 25 || log.filter.Offset != 0 || log.filter.From != nil || log.filter.To != nil {
		t.Fatalf("filter = %+v", log.filter)
	}
}

func TestAuditLogsRejectBadValues(t *testing.T) {
	authtest.Configure(t)
	for _, query := range []string{"?page=0", "?page=x", "?limit=101", "?limit=0", "?from=yesterday", "?to=2026-12-01"} {
		if rec := getAuditLogs(t, &fakeAuditLog{}, "ACCESS_ADMIN", query); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s: %d; want 422", query, rec.Code)
		}
	}
}

func TestAuditLogsMaskPersonalDataAndOmitClientDetails(t *testing.T) {
	authtest.Configure(t)
	log := &fakeAuditLog{total: 1, records: []repository.AuditRecord{{
		ID: 7, Event: "ADMIN_USER_DEACTIVATED", ActorUserID: "admin-1", TargetUserID: "user-lan", Outcome: "SUCCESS",
		Reason: "asked by lan.nguyen@example.com on 0901234567",
		Detail: map[string]any{"notes": []any{"call 0901234567"}},
		At:     time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC),
	}}}

	rec := getAuditLogs(t, log, "ACCESS_ADMIN", "")

	body := rec.Body.String()
	for _, secret := range []string{"lan.nguyen@example.com", "0901234567", `"ip"`, `"userAgent"`} {
		if strings.Contains(body, secret) {
			t.Fatalf("body exposes %s: %s", secret, body)
		}
	}
	var resp struct {
		Data []struct {
			ID, Event, ActorUserID, TargetUserID, Outcome, Reason, At string
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Data) != 1 {
		t.Fatalf("decode: %v %s", err, body)
	}
	if resp.Data[0].ID != "7" || resp.Data[0].TargetUserID != "user-lan" || resp.Data[0].At != "2026-12-01T08:00:00Z" {
		t.Fatalf("row = %+v", resp.Data[0])
	}
}

func TestAuditLogsReportAStoreFailure(t *testing.T) {
	authtest.Configure(t)
	rec := getAuditLogs(t, &fakeAuditLog{err: dependency.Wrap(errors.New("down"))}, "ACCESS_ADMIN", "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s; want 503", rec.Code, rec.Body.String())
	}
}
