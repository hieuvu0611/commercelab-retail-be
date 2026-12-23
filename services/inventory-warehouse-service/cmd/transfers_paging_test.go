package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/domain"
	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/repository"
)

func TestTransferListingIsPagedWithinTheWarehouseScope(t *testing.T) {
	authtest.Configure(t)
	repo := repository.NewInventoryRepository(nil)
	srv := newTestServer(repo, false)
	items := []domain.ReserveLine{{SkuID: "SKU-BALO-BLACK-20L", Quantity: 1}}
	for _, warehouses := range [][2]string{
		{"WH-HCM-01", "WH-OTHER-01"},
		{"WH-HCM-01", "WH-OTHER-02"},
		{"WH-OTHER-01", "WH-HCM-01"},
		{"WH-OTHER-01", "WH-OTHER-02"},
	} {
		if _, err := repo.CreateTransfer(t.Context(), warehouses[0], warehouses[1], "maker", "", items); err != nil {
			t.Fatal(err)
		}
	}
	manager := auth.Identity{UserID: "whm", Roles: []string{"WAREHOUSE_MGR"}, WarehouseScopes: []string{"WH-HCM-01"}}
	seen := map[string]bool{}
	for _, tc := range []struct {
		query string
		rows  int
		meta  response.Metadata
	}{
		{"?page=1&limit=2", 2, response.Metadata{Total: 3, Page: 1, PageCount: 2, Limit: 2}},
		{"?page=2&limit=2", 1, response.Metadata{Total: 3, Page: 2, PageCount: 2, Limit: 2}},
		{"", 3, response.Metadata{Total: 3, Page: 1, PageCount: 1, Limit: 100}},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/inventory/transfers"+tc.query, nil)
		req.Header.Set("Authorization", bearerFor(t, manager))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		var resp struct {
			Data     []domain.WarehouseTransfer `json:"data"`
			Metadata response.Metadata          `json:"metadata"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s: %d %s", tc.query, rec.Code, rec.Body)
		}
		if len(resp.Data) != tc.rows || resp.Metadata != tc.meta {
			t.Fatalf("%s: rows %d metadata %+v, want %d %+v", tc.query, len(resp.Data), resp.Metadata, tc.rows, tc.meta)
		}
		if tc.query != "" {
			for _, transfer := range resp.Data {
				if seen[transfer.TransferID] {
					t.Fatalf("%s: %s repeated across pages", tc.query, transfer.TransferID)
				}
				seen[transfer.TransferID] = true
			}
		}
	}
}
