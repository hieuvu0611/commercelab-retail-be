package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/domain"
	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/repository"
)

const (
	replenishmentBase = "/api/v1/admin/procurement/replenishment-requests"
	lowStockPath      = "/api/v1/admin/procurement/low-stock"
	reorderLevelPath  = "/api/v1/admin/procurement/reorder-levels"
	bottleSKU         = "SKU-BOTTLE-BLUE-500ML"
	backpackSKU       = "SKU-BALO-BLACK-20L"
	raiseBottleBody   = `{"warehouseId":"WH-HCM-01","skuId":"SKU-BOTTLE-BLUE-500ML","quantity":30,"reason":"Peak season"}`
	convertBody       = `{"supplierId":"SUP-HYDRO-01","unitCostVnd":100000,"notes":"from request"}`
)

var (
	buyer      = auth.Identity{UserID: "buyer-01", Roles: []string{"PROCUREMENT"}, WarehouseScopes: []string{"ALL"}}
	opsManager = auth.Identity{UserID: "ops-01", Roles: []string{"OPS_MGR"}, WarehouseScopes: []string{"ALL"}}
	finManager = auth.Identity{UserID: "fin-01", Roles: []string{"FINANCE_MGR"}, WarehouseScopes: []string{"ALL"}}
	hanoiClerk = auth.Identity{UserID: "hn-staff", Roles: []string{"WAREHOUSE_STAFF"}, WarehouseScopes: []string{"WH-HN-01"}}
	hanoiBoss  = auth.Identity{UserID: "hn-boss", Roles: []string{"WAREHOUSE_MGR"}, WarehouseScopes: []string{"WH-HN-01"}}
)

type lowStockRow struct {
	SkuID             string `json:"skuId"`
	Available         int64  `json:"available"`
	ReorderLevel      int64  `json:"reorderLevel"`
	CustomLevel       bool   `json:"customLevel"`
	OpenRequestID     string `json:"openRequestId"`
	OpenRequestStatus string `json:"openRequestStatus"`
}

func decodeData[T any](t *testing.T, body []byte) T {
	t.Helper()
	var out struct {
		Data T `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return out.Data
}

func replenishmentServer(t *testing.T) (http.Handler, *repository.InventoryRepository) {
	t.Helper()
	authtest.Configure(t)
	repo := repository.NewInventoryRepository(nil)
	return newTestServer(repo, false, WithLowStockThreshold(10)), repo
}

func lowStock(t *testing.T, srv http.Handler, warehouse string) map[string]lowStockRow {
	t.Helper()
	rec := call(t, srv, http.MethodGet, lowStockPath+"?warehouseId="+warehouse, "", &buyer)
	if rec.Code != http.StatusOK {
		t.Fatalf("low stock: %d %s", rec.Code, rec.Body)
	}
	rows := map[string]lowStockRow{}
	for _, row := range decodeData[[]lowStockRow](t, rec.Body.Bytes()) {
		rows[row.SkuID] = row
	}
	return rows
}

func raiseRequest(t *testing.T, srv http.Handler, body string, id auth.Identity) domain.ReplenishmentRequest {
	t.Helper()
	rec := call(t, srv, http.MethodPost, replenishmentBase, body, &id)
	if rec.Code != http.StatusCreated {
		t.Fatalf("raise: %d %s", rec.Code, rec.Body)
	}
	return decodeData[domain.ReplenishmentRequest](t, rec.Body.Bytes())
}

func expectStatus(t *testing.T, srv http.Handler, method, path, body string, id auth.Identity, want int) {
	t.Helper()
	rec := call(t, srv, method, path, body, &id)
	if rec.Code != want {
		t.Errorf("%s %s as %s = %d, want %d (%s)", method, path, id.UserID, rec.Code, want, rec.Body)
	}
}

func TestLowStockUsesAvailableQuantityAndReorderLevel(t *testing.T) {
	srv, repo := replenishmentServer(t)

	rows := lowStock(t, srv, "WH-HCM-01")
	if row, ok := rows[backpackSKU]; !ok || row.Available != 10 || row.ReorderLevel != 10 || row.CustomLevel {
		t.Fatalf("quantity equal to the default level must be listed: %+v", rows)
	}
	if _, ok := rows[bottleSKU]; ok {
		t.Fatalf("quantity above the level must not be listed: %+v", rows)
	}

	if _, err := repo.ReserveForOrder(t.Context(), "O-LOW", "WH-HCM-01", []domain.ReserveLine{{SkuID: bottleSKU, Quantity: 15}}); err != nil {
		t.Fatal(err)
	}
	if row := lowStock(t, srv, "WH-HCM-01")[bottleSKU]; row.Available != 5 {
		t.Fatalf("reserved stock must not count as sellable: %+v", row)
	}

	expectStatus(t, srv, http.MethodPut, reorderLevelPath, `{"warehouseId":"WH-HCM-01","skuId":"SKU-BALO-BLACK-20L","reorderLevel":2}`, buyer, http.StatusOK)
	if _, ok := lowStock(t, srv, "WH-HCM-01")[backpackSKU]; ok {
		t.Fatal("a lower custom level must remove the SKU from the list")
	}
	if row := lowStock(t, srv, "WH-HN-01")[backpackSKU]; row.ReorderLevel != 10 || row.CustomLevel {
		t.Fatalf("a level belongs to one warehouse: %+v", row)
	}

	expectStatus(t, srv, http.MethodPut, reorderLevelPath, `{"warehouseId":"WH-HCM-01","skuId":"SKU-BALO-BLACK-20L","reorderLevel":-1}`, buyer, http.StatusBadRequest)
	expectStatus(t, srv, http.MethodPut, reorderLevelPath, `{"warehouseId":"WH-HCM-01","skuId":"SKU-BALO-BLACK-20L"}`, buyer, http.StatusBadRequest)
	expectStatus(t, srv, http.MethodPut, reorderLevelPath, `{"warehouseId":"WH-HCM-01","skuId":"SKU-NONE","reorderLevel":4}`, buyer, http.StatusNotFound)
	expectStatus(t, srv, http.MethodPut, reorderLevelPath, `{"warehouseId":"WH-HCM-01","skuId":"SKU-BALO-BLACK-20L","reorderLevel":4}`, hanoiClerk, http.StatusForbidden)
	expectStatus(t, srv, http.MethodPut, reorderLevelPath, `{"warehouseId":"WH-HCM-01","skuId":"SKU-BALO-BLACK-20L","reorderLevel":4}`, finManager, http.StatusForbidden)
	expectStatus(t, srv, http.MethodGet, lowStockPath+"?warehouseId=WH-HCM-01", "", hanoiClerk, http.StatusForbidden)
	expectStatus(t, srv, http.MethodGet, lowStockPath, "", buyer, http.StatusBadRequest)
}

func TestReplenishmentRequestNeedsASecondPersonBeforeOrdering(t *testing.T) {
	srv, repo := replenishmentServer(t)
	request := raiseRequest(t, srv, raiseBottleBody, opsManager)
	if request.Status != domain.ReplenishmentPending || request.RequestedBy != opsManager.UserID || request.Quantity != 30 {
		t.Fatalf("new request: %+v", request)
	}
	byID := replenishmentBase + "/" + request.RequestID

	expectStatus(t, srv, http.MethodPost, replenishmentBase, raiseBottleBody, buyer, http.StatusConflict)
	expectStatus(t, srv, http.MethodPost, byID+"/purchase-order", convertBody, buyer, http.StatusConflict)
	expectStatus(t, srv, http.MethodPost, byID+"/approve", `{}`, opsManager, http.StatusForbidden)
	expectStatus(t, srv, http.MethodPost, byID+"/reject", `{}`, opsManager, http.StatusForbidden)
	expectStatus(t, srv, http.MethodPost, byID+"/approve", `{}`, buyer, http.StatusForbidden)
	expectStatus(t, srv, http.MethodPost, byID+"/approve", `{}`, hanoiBoss, http.StatusForbidden)

	rec := call(t, srv, http.MethodPost, byID+"/approve", `{}`, &finManager)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
	if approved := decodeData[domain.ReplenishmentRequest](t, rec.Body.Bytes()); approved.Status != domain.ReplenishmentApproved || approved.DecidedBy != finManager.UserID {
		t.Fatalf("approved: %+v", approved)
	}
	expectStatus(t, srv, http.MethodPost, byID+"/approve", `{}`, finManager, http.StatusConflict)
	expectStatus(t, srv, http.MethodPost, byID+"/purchase-order", `{"supplierId":"SUP-NONE","unitCostVnd":1}`, buyer, http.StatusNotFound)
	expectStatus(t, srv, http.MethodPost, byID+"/purchase-order", `{"supplierId":"SUP-HYDRO-01","unitCostVnd":-1}`, buyer, http.StatusBadRequest)
	expectStatus(t, srv, http.MethodPost, byID+"/purchase-order", convertBody, hanoiBoss, http.StatusForbidden)
	expectStatus(t, srv, http.MethodPost, byID+"/purchase-order", convertBody, finManager, http.StatusForbidden)

	rec = call(t, srv, http.MethodPost, byID+"/purchase-order", convertBody, &buyer)
	if rec.Code != http.StatusCreated {
		t.Fatalf("convert: %d %s", rec.Code, rec.Body)
	}
	ordered := decodeData[domain.ReplenishmentRequest](t, rec.Body.Bytes())
	if ordered.Status != domain.ReplenishmentOrdered || ordered.POID == "" {
		t.Fatalf("ordered: %+v", ordered)
	}
	po, found, err := repo.GetPurchaseOrder(t.Context(), ordered.POID)
	if err != nil || !found || po.Status != domain.POStatusPendingApproval || po.CreatedBy != buyer.UserID ||
		po.WarehouseID != "WH-HCM-01" || po.TotalAmountVND != 3_000_000 || len(po.Lines) != 1 || po.Lines[0].SkuID != bottleSKU {
		t.Fatalf("purchase order: %+v, %v, %v", po, found, err)
	}
	expectStatus(t, srv, http.MethodPost, byID+"/purchase-order", convertBody, buyer, http.StatusConflict)
	orders, err := repo.ListPurchaseOrders(t.Context(), nil, "")
	if err != nil || len(orders) != 1 {
		t.Fatalf("exactly one purchase order expected: %d, %v", len(orders), err)
	}
	raiseRequest(t, srv, raiseBottleBody, buyer)
}

func TestReplenishmentRejectionAndScope(t *testing.T) {
	srv, _ := replenishmentServer(t)
	hcm := raiseRequest(t, srv, `{"warehouseId":"WH-HCM-01","skuId":"SKU-BALO-BLACK-20L","quantity":5,"reason":"low"}`, hcmStaff)
	raiseRequest(t, srv, `{"warehouseId":"WH-HN-01","skuId":"SKU-BALO-BLACK-20L","quantity":5,"reason":"low"}`, hanoiClerk)

	if row := lowStock(t, srv, "WH-HCM-01")[backpackSKU]; row.OpenRequestID != hcm.RequestID || row.OpenRequestStatus != domain.ReplenishmentPending {
		t.Fatalf("open request must show on the low-stock row: %+v", row)
	}
	rec := call(t, srv, http.MethodGet, replenishmentBase, "", &hanoiClerk)
	if list := decodeData[[]domain.ReplenishmentRequest](t, rec.Body.Bytes()); rec.Code != http.StatusOK || len(list) != 1 || list[0].WarehouseID != "WH-HN-01" {
		t.Fatalf("scoped list: %d %s", rec.Code, rec.Body)
	}
	expectStatus(t, srv, http.MethodGet, replenishmentBase+"?warehouseId=WH-HCM-01", "", hanoiClerk, http.StatusForbidden)
	expectStatus(t, srv, http.MethodPost, replenishmentBase, raiseBottleBody, hanoiClerk, http.StatusForbidden)
	expectStatus(t, srv, http.MethodPost, replenishmentBase, raiseBottleBody, finManager, http.StatusForbidden)

	for _, body := range []string{
		`{"warehouseId":"WH-HCM-01","skuId":"SKU-BOTTLE-BLUE-500ML","quantity":0,"reason":"x"}`,
		`{"warehouseId":"WH-HCM-01","skuId":"SKU-BOTTLE-BLUE-500ML","quantity":1000001,"reason":"x"}`,
		`{"warehouseId":"WH-HCM-01","skuId":"SKU-BOTTLE-BLUE-500ML","quantity":1,"reason":" "}`,
		`{"skuId":"SKU-BOTTLE-BLUE-500ML","quantity":1,"reason":"x"}`,
	} {
		expectStatus(t, srv, http.MethodPost, replenishmentBase, body, buyer, http.StatusBadRequest)
	}
	expectStatus(t, srv, http.MethodPost, replenishmentBase, `{"warehouseId":"WH-HCM-01","skuId":"SKU-NONE","quantity":1,"reason":"x"}`, buyer, http.StatusNotFound)
	expectStatus(t, srv, http.MethodPost, replenishmentBase+"/RR-NONE/approve", `{}`, finManager, http.StatusNotFound)

	byID := replenishmentBase + "/" + hcm.RequestID
	expectStatus(t, srv, http.MethodPost, byID+"/reject", `{"note":"Enough in transit"}`, finManager, http.StatusOK)
	expectStatus(t, srv, http.MethodPost, byID+"/purchase-order", convertBody, buyer, http.StatusConflict)
	expectStatus(t, srv, http.MethodPost, byID+"/approve", `{}`, finManager, http.StatusConflict)
}

func approvedRequest(t *testing.T, srv http.Handler) domain.ReplenishmentRequest {
	t.Helper()
	request := raiseRequest(t, srv, raiseBottleBody, buyer)
	expectStatus(t, srv, http.MethodPost, replenishmentBase+"/"+request.RequestID+"/approve", `{}`, opsManager, http.StatusOK)
	return request
}

func storedRequest(t *testing.T, repo *repository.InventoryRepository, requestID string) domain.ReplenishmentRequest {
	t.Helper()
	request, found, err := repo.GetReplenishmentRequest(t.Context(), requestID)
	if err != nil || !found {
		t.Fatalf("request %s: found=%v err=%v", requestID, found, err)
	}
	return request
}

func orderRequest(t *testing.T, srv http.Handler, requestID string) string {
	t.Helper()
	rec := call(t, srv, http.MethodPost, replenishmentBase+"/"+requestID+"/purchase-order", convertBody, &buyer)
	if rec.Code != http.StatusCreated {
		t.Fatalf("order: %d %s", rec.Code, rec.Body)
	}
	return decodeData[domain.ReplenishmentRequest](t, rec.Body.Bytes()).POID
}

func TestCancellingAnApprovedRequestFreesTheSKU(t *testing.T) {
	srv, repo := replenishmentServer(t)
	request := approvedRequest(t, srv)
	cancelPath := replenishmentBase + "/" + request.RequestID + "/cancel"

	expectStatus(t, srv, http.MethodPost, cancelPath, `{"reason":""}`, opsManager, http.StatusBadRequest)
	expectStatus(t, srv, http.MethodPost, cancelPath, `{"reason":"No longer needed"}`, hanoiBoss, http.StatusForbidden)
	expectStatus(t, srv, http.MethodPost, cancelPath, `{"reason":"No longer needed"}`, buyer, http.StatusOK)

	got := storedRequest(t, repo, request.RequestID)
	if got.Status != domain.ReplenishmentCancelled || got.CancelledBy != buyer.UserID || got.CancelledAt == nil ||
		got.CancellationReason != "No longer needed" || got.DecidedBy != opsManager.UserID {
		t.Fatalf("cancelled request = %+v", got)
	}
	expectStatus(t, srv, http.MethodPost, cancelPath, `{"reason":"again"}`, opsManager, http.StatusConflict)
	raiseRequest(t, srv, raiseBottleBody, buyer)
}

func TestOnlyTheRequesterOrAnApproverCancels(t *testing.T) {
	srv, _ := replenishmentServer(t)
	request := approvedRequest(t, srv)
	otherBuyer := auth.Identity{UserID: "buyer-02", Roles: []string{"PROCUREMENT"}, WarehouseScopes: []string{"ALL"}}
	cancelPath := replenishmentBase + "/" + request.RequestID + "/cancel"

	expectStatus(t, srv, http.MethodPost, cancelPath, `{"reason":"not mine"}`, otherBuyer, http.StatusForbidden)
	expectStatus(t, srv, http.MethodPost, cancelPath, `{"reason":"budget"}`, finManager, http.StatusOK)
}

func TestRejectingThePurchaseOrderReopensTheRequest(t *testing.T) {
	srv, repo := replenishmentServer(t)
	request := approvedRequest(t, srv)
	poID := orderRequest(t, srv, request.RequestID)

	expectStatus(t, srv, http.MethodPost, "/api/v1/admin/procurement/orders/"+poID+"/reject", `{"reason":"price"}`, opsManager, http.StatusOK)

	got := storedRequest(t, repo, request.RequestID)
	if got.Status != domain.ReplenishmentApproved || got.POID != "" {
		t.Fatalf("reopened request = %+v", got)
	}
	po, found, err := repo.GetPurchaseOrder(t.Context(), poID)
	if err != nil || !found || po.ReplenishmentRequestID != request.RequestID {
		t.Fatalf("purchase order = %+v found=%v err=%v", po, found, err)
	}
	if second := orderRequest(t, srv, request.RequestID); second == poID {
		t.Fatalf("expected a new purchase order, got %s", second)
	}
}

func TestRejectingThePurchaseOrderClosesARequestAlreadyReplaced(t *testing.T) {
	srv, repo := replenishmentServer(t)
	request := approvedRequest(t, srv)
	poID := orderRequest(t, srv, request.RequestID)
	newer := raiseRequest(t, srv, raiseBottleBody, buyer)

	expectStatus(t, srv, http.MethodPost, "/api/v1/admin/procurement/orders/"+poID+"/reject", `{"reason":"price"}`, opsManager, http.StatusOK)

	got := storedRequest(t, repo, request.RequestID)
	if got.Status != domain.ReplenishmentCancelled || got.POID != "" || got.CancellationCode != domain.CancellationSuperseded ||
		got.CancelledBy != opsManager.UserID {
		t.Fatalf("superseded request = %+v", got)
	}
	if status := storedRequest(t, repo, newer.RequestID).Status; status != domain.ReplenishmentPending {
		t.Fatalf("newer request status = %s", status)
	}
}
