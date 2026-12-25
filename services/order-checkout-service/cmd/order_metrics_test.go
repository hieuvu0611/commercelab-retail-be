package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/orders"
)

func TestOrderMetricsAreOnlyForInternalServices(t *testing.T) {
	f := newOrderFixture(t)
	f.placeOne(t)
	if err := internalauth.Configure("internal-test-secret"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(internalauth.Reset)
	get := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/orders/internal/metrics?period=ALL", nil)
		if token != "" {
			req.Header.Set(internalauth.Header, token)
		}
		rec := httptest.NewRecorder()
		f.srv.ServeHTTP(rec, req)
		return rec
	}

	if rec := get(""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("without token = %d", rec.Code)
	}
	rec := get("internal-test-secret")
	got := decodeJSON[struct{ Data orders.Metrics }](t, rec)
	if rec.Code != http.StatusOK || got.Data.TotalOrders != 1 || got.Data.ConfirmedOrders != 0 {
		t.Fatalf("metrics = %d %s", rec.Code, rec.Body.String())
	}
}
