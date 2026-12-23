package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
	"github.com/hieuvu0611/commercelab-retail-be/services/fulfillment-shipping-service/internal/shipment"
)

func TestClosingACaseIsInternalAndRepeatable(t *testing.T) {
	if err := internalauth.Configure("internal-test-secret"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(internalauth.Reset)
	store := shipment.NewMemoryStore()
	mux := http.NewServeMux()
	registerInternalCaseRoutes(mux, store)
	seeded := shipment.Shipment{ShipmentID: "SHP-CLOSE", OrderID: "O-CLOSE", WarehouseID: "WH-HCM-01", Version: 1}
	ctx := context.Background()
	stored, _, err := store.Create(ctx, seeded, "evt-create")
	if err != nil {
		t.Fatal(err)
	}
	c := shipment.NewCase(stored, shipment.CaseDeliveryFailed, "", 0, "absent", time.Now())
	if err := store.SaveWith(ctx, stored, stored.Version, shipment.SaveOptions{Case: &c}); err != nil {
		t.Fatal(err)
	}
	closeCase := func(id, token string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/internal/cases/"+id+"/close", nil)
		if token != "" {
			req.Header.Set(internalauth.Header, token)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}

	read := func(id string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/internal/cases/"+id, nil)
		req.Header.Set(internalauth.Header, "internal-test-secret")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	if rec := read(c.CaseID); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"OPEN"`) {
		t.Fatalf("open case = %d %s", rec.Code, rec.Body.String())
	}
	if rec := read("CASE-UNKNOWN"); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "CASE_NOT_FOUND") {
		t.Fatalf("unknown case = %d %s", rec.Code, rec.Body.String())
	}
	if code := closeCase(c.CaseID, ""); code != http.StatusUnauthorized {
		t.Fatalf("without token = %d", code)
	}
	for _, id := range []string{c.CaseID, c.CaseID, "CASE-UNKNOWN"} {
		if code := closeCase(id, "internal-test-secret"); code != http.StatusNoContent {
			t.Fatalf("close %s = %d", id, code)
		}
	}
	open, total, err := store.ListCases(ctx, shipment.CaseFilter{Status: shipment.CaseOpen, AllWarehouses: true})
	if err != nil || total != 0 {
		t.Fatalf("still open: %+v, %v", open, err)
	}
	closed, _, err := store.ListCases(ctx, shipment.CaseFilter{AllWarehouses: true})
	if err != nil || len(closed) != 1 || closed[0].Status != shipment.CaseClosed {
		t.Fatalf("cases = %+v, %v", closed, err)
	}
}
