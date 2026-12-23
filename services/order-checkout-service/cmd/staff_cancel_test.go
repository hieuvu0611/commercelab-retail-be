package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
)

func (f *orderFixture) staffCancel(t *testing.T, token, orderID, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/orders/"+orderID+"/cancel", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	return rec
}

func TestSupportCancelsACustomersPaidOrderWithAReason(t *testing.T) {
	f := newOrderFixture(t)
	id := f.paidOrder(t)
	agent := bearer(t, "cskh-1", "SUPPORT_AGENT")
	for _, body := range []string{`{}`, `{"reasonCode":"BECAUSE"}`, `{"reasonCode":"SELLER_FAULT","note":"` + strings.Repeat("a", 201) + `"}`} {
		if rec := f.staffCancel(t, agent, id, body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if rec := f.staffCancel(t, bearer(t, "user-lan", "CUSTOMER"), id, `{"reasonCode":"SELLER_FAULT"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("customer: %d", rec.Code)
	}
	rec := f.staffCancel(t, agent, id, `{"reasonCode":"SELLER_FAULT","note":"wrong colour listed"}`)
	got := decodeJSON[cancelResp](t, rec)
	if rec.Code != http.StatusOK || got.Data.Status != "CANCELLED" || got.Data.RefundObligation == nil || got.Data.RefundObligation.AmountVND != 660000 {
		t.Fatalf("cancel: %d %s", rec.Code, rec.Body)
	}
}

func TestTheInternalOrderDetailNamesTheCustomer(t *testing.T) {
	f := newOrderFixture(t)
	id := f.paidOrder(t)
	if err := internalauth.Configure(outcomeToken); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(internalauth.Reset)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/orders/internal/"+id, nil)
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", rec.Code)
	}
	req.Header.Set(internalauth.Header, outcomeToken)
	rec = httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `"customerId":"user-lan"`) || !strings.Contains(body, `"unitPriceVnd":300000`) {
		t.Fatalf("detail: %d %s", rec.Code, body)
	}
}

func TestOnlyTheStaffViewShowsTheCancelReason(t *testing.T) {
	f := newOrderFixture(t)
	id := f.paidOrder(t)
	agent := bearer(t, "cskh-1", "SUPPORT_AGENT")
	if rec := f.staffCancel(t, agent, id, `{"reasonCode":"SELLER_FAULT","note":"wrong colour listed"}`); rec.Code != http.StatusOK {
		t.Fatalf("cancel: %d %s", rec.Code, rec.Body)
	}

	staff := f.get(t, agent, "/api/v1/admin/orders/"+id).Body.String()
	customer := f.get(t, bearer(t, "user-lan", "CUSTOMER"), "/api/v1/orders/"+id).Body.String()

	if !strings.Contains(staff, `"cancelReason":"`) || !strings.Contains(staff, "SELLER_FAULT") {
		t.Fatalf("staff view: %s", staff)
	}
	if strings.Contains(customer, "cancelReason") || !strings.Contains(customer, id) {
		t.Fatalf("customer view: %s", customer)
	}
}
