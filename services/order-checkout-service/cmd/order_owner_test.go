package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
)

func TestOrderOwnerIsOnlyForInternalServices(t *testing.T) {
	f := newOrderFixture(t)
	id := f.placeOne(t)
	if err := internalauth.Configure("internal-test-secret"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(internalauth.Reset)
	get := func(orderID, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/orders/internal/"+orderID+"/owner", nil)
		if token != "" {
			req.Header.Set(internalauth.Header, token)
		}
		rec := httptest.NewRecorder()
		f.srv.ServeHTTP(rec, req)
		return rec
	}

	if rec := get(id, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("without token = %d", rec.Code)
	}
	rec := get(id, "internal-test-secret")
	got := decodeJSON[struct{ Data orderOwner }](t, rec)
	if rec.Code != http.StatusOK || got.Data != (orderOwner{UserID: "user-lan", PaymentMethod: "PREPAID", Channel: "ONLINE"}) {
		t.Fatalf("owner = %d %s", rec.Code, rec.Body.String())
	}
	if rec := get("O-NONE", "internal-test-secret"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown order = %d", rec.Code)
	}
}
