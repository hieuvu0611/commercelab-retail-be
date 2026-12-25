package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
	"github.com/hieuvu0611/commercelab-retail-be/services/fulfillment-shipping-service/internal/shipment"
)

func TestDeliveryMetricsAreOnlyForInternalServices(t *testing.T) {
	e := newEnv(t)
	if err := internalauth.Configure("internal-test-secret"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(internalauth.Reset)
	get := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/shipments/internal/metrics?period=ALL", nil)
		if token != "" {
			req.Header.Set(internalauth.Header, token)
		}
		rec := httptest.NewRecorder()
		e.srv.ServeHTTP(rec, req)
		return rec
	}

	if rec := get(""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("without token = %d", rec.Code)
	}
	rec := get("internal-test-secret")
	if rec.Code != http.StatusOK || decode[shipment.DeliveryMetrics](t, rec) != (shipment.DeliveryMetrics{}) {
		t.Fatalf("metrics = %d %s", rec.Code, rec.Body.String())
	}
}
