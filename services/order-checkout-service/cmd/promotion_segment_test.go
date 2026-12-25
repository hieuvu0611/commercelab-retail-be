package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/promotion"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/voucher"
)

func TestUnsupportedSegmentsAreRefusedAndNeverAdvertised(t *testing.T) {
	authtest.Configure(t)
	campaign := func(id, code, segment string) promotion.Campaign {
		return promotion.Campaign{CampaignID: id, Code: code, Name: code, DiscountType: promotion.TypeFixedAmount, DiscountValue: 1000,
			TotalQuota: 5, PerCustomerLimit: 1, CustomerSegment: segment, Status: promotion.StatusActive}
	}
	store := promotion.NewMemoryStore(campaign("CAMP-VIP", "VIPONLY", promotion.SegmentVIP), campaign("CAMP-ALL", "EVERY", promotion.SegmentAll))
	vStore := voucher.NewMemoryStore()
	srv := NewServer(nil, voucher.NewService(vStore), voucher.NewAdmin(vStore), store)
	token := promoBearer(t, "user-mkt", RoleMarketing)

	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/admin/promotions"},
		{http.MethodPut, "/api/v1/admin/promotions/CAMP-ALL"},
		{http.MethodPatch, "/api/v1/admin/promotions/CAMP-ALL"},
	} {
		for _, segment := range []string{"VIP", "GOLD"} {
			body := `{"code":"NEWSEG","name":"Seg","discountType":"FIXED_AMOUNT","discountValue":1,"totalQuota":1,"perCustomerLimit":1,"status":"ACTIVE","customerSegment":"` + segment + `"}`
			req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "UNSUPPORTED_CUSTOMER_SEGMENT") {
				t.Errorf("%s %s = %d %s", tc.method, segment, rec.Code, rec.Body.String())
			}
		}
	}

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/promotions/active", nil))
	if strings.Contains(rec.Body.String(), "CAMP-VIP") || !strings.Contains(rec.Body.String(), "CAMP-ALL") {
		t.Errorf("public list = %s", rec.Body.String())
	}
}
