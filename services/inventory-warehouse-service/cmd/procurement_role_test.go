package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/repository"
)

func TestProcurementRoleAccess(t *testing.T) {
	authtest.Configure(t)
	srv := newTestServer(repository.NewInventoryRepository(nil), false)

	buyer := auth.Identity{UserID: "buyer-01", Roles: []string{"PROCUREMENT"}}
	scopedBuyer := auth.Identity{UserID: "buyer-02", Roles: []string{"PROCUREMENT", "WAREHOUSE_STAFF"}, WarehouseScopes: []string{"WH-HN-01"}}
	poBody := `{"supplierId":"SUP-EVEREST-01","warehouseId":"WH-HCM-01","lines":[{"skuId":"SKU-BALO-BLACK-20L","orderedQty":5,"unitCostVnd":100000}]}`

	expect := func(t *testing.T, method, path, body string, who auth.Identity, status int) string {
		t.Helper()
		rec := call(t, srv, method, path, body, &who)
		if rec.Code != status {
			t.Fatalf("%s %s: expected %d, got %d (%s)", method, path, status, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	t.Run("manages suppliers and purchase orders in any warehouse", func(t *testing.T) {
		expect(t, http.MethodGet, "/api/v1/admin/procurement/suppliers", "", buyer, http.StatusOK)
		expect(t, http.MethodPost, "/api/v1/admin/procurement/suppliers", `{"name":"Buyer Supplier","code":"BUYER"}`, buyer, http.StatusCreated)

		var created struct {
			Data struct {
				POID string `json:"poId"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(expect(t, http.MethodPost, "/api/v1/admin/procurement/orders", poBody, buyer, http.StatusCreated)), &created); err != nil {
			t.Fatal(err)
		}

		list := expect(t, http.MethodGet, "/api/v1/admin/procurement/orders", "", buyer, http.StatusOK)
		if !strings.Contains(list, created.Data.POID) {
			t.Fatalf("expected the new order in the list, got %s", list)
		}
		expect(t, http.MethodGet, "/api/v1/admin/procurement/orders/"+created.Data.POID, "", buyer, http.StatusOK)
		expect(t, http.MethodPost, "/api/v1/admin/procurement/orders/"+created.Data.POID+"/approve", "", buyer, http.StatusForbidden)
		expect(t, http.MethodPost, "/api/v1/admin/procurement/orders/"+created.Data.POID+"/reject", `{"reason":"no"}`, buyer, http.StatusForbidden)
	})

	t.Run("has no warehouse operations", func(t *testing.T) {
		expect(t, http.MethodPost, "/api/v1/admin/inventory/receiving/inspections", `{}`, buyer, http.StatusForbidden)
		expect(t, http.MethodGet, "/api/v1/admin/inventory/receiving/inspections", "", buyer, http.StatusForbidden)
		expect(t, http.MethodGet, "/api/v1/admin/inventory/supplier-returns", "", buyer, http.StatusForbidden)
		expect(t, http.MethodGet, "/api/v1/admin/inventory/stocktakes", "", buyer, http.StatusForbidden)
		expect(t, http.MethodGet, "/api/v1/admin/inventory/adjustments", "", buyer, http.StatusForbidden)
	})

	t.Run("stays inside its warehouse when it also works in one", func(t *testing.T) {
		expect(t, http.MethodPost, "/api/v1/admin/procurement/orders", poBody, scopedBuyer, http.StatusForbidden)
	})
}
