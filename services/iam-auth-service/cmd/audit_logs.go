package main

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/redact"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/repository"
)

type AuditReader interface {
	ListAuditRecords(ctx context.Context, f repository.AuditFilter) ([]repository.AuditRecord, int, error)
}

var auditReaderRoles = []string{"SUPPORT_LEAD", "WAREHOUSE_MGR", "FINANCE_MGR", "OPS_MGR", "ACCESS_ADMIN"}

const maxAuditPage = 1_000_000

type auditRecordJSON struct {
	ID           string `json:"id"`
	Event        string `json:"event"`
	ActorUserID  string `json:"actorUserId"`
	TargetUserID string `json:"targetUserId"`
	Outcome      string `json:"outcome"`
	Reason       string `json:"reason"`
	Detail       any    `json:"detail"`
	At           string `json:"at"`
}

func maskedValue(value any) any {
	switch typed := value.(type) {
	case string:
		return redact.Text(typed)
	case map[string]any:
		masked := make(map[string]any, len(typed))
		for key, entry := range typed {
			masked[key] = maskedValue(entry)
		}
		return masked
	case []any:
		masked := make([]any, len(typed))
		for i, entry := range typed {
			masked[i] = maskedValue(entry)
		}
		return masked
	default:
		return value
	}
}

func parseAuditFilter(r *http.Request) (repository.AuditFilter, int, map[string][]string) {
	query := r.URL.Query()
	fieldErrors := map[string][]string{}
	number := func(name string, fallback, max int) int {
		raw := query.Get(name)
		if raw == "" {
			return fallback
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > max {
			fieldErrors[name] = []string{name + " must be a whole number from 1 to " + strconv.Itoa(max)}
		}
		return n
	}
	moment := func(name string) *time.Time {
		raw := query.Get(name)
		if raw == "" {
			return nil
		}
		at, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			fieldErrors[name] = []string{name + " must be a date and time such as 2026-01-31T00:00:00Z"}
			return nil
		}
		return &at
	}
	page := number("page", 1, maxAuditPage)
	limit := number("limit", defaultPageLimit, maxPageLimit)
	return repository.AuditFilter{
		ActorID: query.Get("actorId"),
		Event:   query.Get("event"),
		From:    moment("from"),
		To:      moment("to"),
		Limit:   limit,
		Offset:  (page - 1) * limit,
	}, page, fieldErrors
}

func registerAuditRoutes(mux *http.ServeMux, log AuditReader) {
	list := func(w http.ResponseWriter, r *http.Request) {
		filter, page, fieldErrors := parseAuditFilter(r)
		if len(fieldErrors) != 0 {
			response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed", fieldErrors)
			return
		}
		records, total, err := log.ListAuditRecords(r.Context(), filter)
		if dependency.IsUnavailable(err) {
			dependency.WriteUnavailable(w, r, err)
			return
		}
		if err != nil {
			response.Error(w, r, http.StatusInternalServerError, "AUDIT_LOG_FAILED", "Could not read the audit log", nil)
			return
		}
		rows := make([]auditRecordJSON, 0, len(records))
		for _, record := range records {
			rows = append(rows, auditRecordJSON{
				ID:           strconv.FormatInt(record.ID, 10),
				Event:        record.Event,
				ActorUserID:  record.ActorUserID,
				TargetUserID: record.TargetUserID,
				Outcome:      record.Outcome,
				Reason:       redact.Text(record.Reason),
				Detail:       maskedValue(record.Detail),
				At:           record.At.UTC().Format(time.RFC3339),
			})
		}
		response.JSON(w, http.StatusOK, "Audit log retrieved", rows, &response.Metadata{
			Total: int64(total), Page: page, PageCount: (total + filter.Limit - 1) / filter.Limit, Limit: filter.Limit,
		})
	}
	mux.Handle("GET /api/v1/admin/audit-logs",
		auth.RequireAuth(auth.RequireRole(auditReaderRoles...)(http.HandlerFunc(list))))
}
