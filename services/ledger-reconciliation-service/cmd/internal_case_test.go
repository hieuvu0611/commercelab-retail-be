package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/internal/domain"
)

const internalCases = "/api/v1/internal/ledger/discrepancies"

func (d caseDesk) internal(method, path, body, token string) *httptest.ResponseRecorder {
	d.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set(internalauth.Header, token)
	}
	rec := httptest.NewRecorder()
	d.srv.ServeHTTP(rec, req)
	return rec
}

func internalData[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var body struct {
		Data T `json:"data"`
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Data
}

func TestOnlyServicesReadAndAssignDiscrepancies(t *testing.T) {
	d := newCaseDesk(t)
	if err := internalauth.Configure("case-queue-secret"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(internalauth.Reset)
	d.reconcile("TXN-1,O-1,COLLECTION,660000,6600,650000,2026-10-26T10:00:00Z\n")

	if rec := d.internal(http.MethodGet, internalCases, "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous list = %d", rec.Code)
	}
	open := internalData[[]domain.ReconciliationCase](t, d.internal(http.MethodGet, internalCases, "", "case-queue-secret"))
	if len(open) == 0 {
		t.Fatal("no open discrepancy listed")
	}
	id := open[0].CaseID

	due := time.Date(2030, 1, 2, 3, 0, 0, 0, time.UTC)
	body := `{"ownerId":"fin-02","dueAt":"2030-01-02T03:00:00Z"}`
	if rec := d.internal(http.MethodPut, internalCases+"/"+id+"/assignment", body, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous assign = %d", rec.Code)
	}
	internalData[domain.ReconciliationCase](t, d.internal(http.MethodPut, internalCases+"/"+id+"/assignment", body, "case-queue-secret"))

	got := internalData[domain.ReconciliationCase](t, d.internal(http.MethodGet, internalCases+"/"+id, "", "case-queue-secret"))
	if got.AssignedTo != "fin-02" || got.ActionDueAt == nil || !got.ActionDueAt.Equal(due) {
		t.Fatalf("assignment not kept: %+v", got)
	}
	for name, bad := range map[string]string{
		"no due time": `{"ownerId":"fin-02"}`,
		"long owner":  `{"ownerId":"` + strings.Repeat("x", 65) + `","dueAt":"2030-01-02T03:00:00Z"}`,
	} {
		if rec := d.internal(http.MethodPut, internalCases+"/"+id+"/assignment", bad, "case-queue-secret"); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d %s", name, rec.Code, rec.Body)
		}
	}
	if rec := d.internal(http.MethodGet, internalCases+"/nope", "", "case-queue-secret"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown case = %d", rec.Code)
	}
}

func TestAResolvedDiscrepancyLeavesTheOpenListAndRefusesAssignment(t *testing.T) {
	d := newCaseDesk(t)
	if err := internalauth.Configure("case-queue-secret"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(internalauth.Reset)
	d.reconcile("TXN-1,O-1,COLLECTION,660000,6600,650000,2026-10-26T10:00:00Z\n")
	open := internalData[[]domain.ReconciliationCase](t, d.internal(http.MethodGet, internalCases, "", "case-queue-secret"))
	var target domain.ReconciliationCase
	for _, c := range open {
		if c.Kind != domain.CaseMissing {
			target = c
		}
	}
	d.act(target.CaseID, "propose", proposalBody, &maker, 200, "")
	d.act(target.CaseID, "approve", "", &checker, 200, "")

	for _, c := range internalData[[]domain.ReconciliationCase](t, d.internal(http.MethodGet, internalCases, "", "case-queue-secret")) {
		if c.CaseID == target.CaseID {
			t.Fatalf("resolved case still open: %+v", c)
		}
	}
	rec := d.internal(http.MethodPut, internalCases+"/"+target.CaseID+"/assignment", `{"ownerId":"fin-02","dueAt":"2030-01-02T03:00:00Z"}`, "case-queue-secret")
	if rec.Code != http.StatusConflict {
		t.Fatalf("assign resolved = %d %s", rec.Code, rec.Body)
	}
}
