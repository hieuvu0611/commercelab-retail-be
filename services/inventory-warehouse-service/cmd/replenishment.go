package main

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/request"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/domain"
	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/repository"
)

const replenishmentPath = "/api/v1/admin/procurement/replenishment-requests"

var replenishmentApproverRoles = []string{"PROCUREMENT_MGR", "OPS_MGR", "OPS_DIRECTOR", "FINANCE_MGR", "ADMIN"}

func writeReplenishmentError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case dependency.IsUnavailable(err):
		dependency.WriteUnavailable(w, r, err)
	case errors.Is(err, domain.ErrReplenishmentNotFound):
		response.Error(w, r, http.StatusNotFound, "REPLENISHMENT_NOT_FOUND", err.Error(), nil)
	case errors.Is(err, domain.ErrStockRecordNotFound):
		response.Error(w, r, http.StatusNotFound, "SKU_NOT_FOUND", err.Error(), nil)
	case errors.Is(err, domain.ErrSupplierNotFound):
		response.Error(w, r, http.StatusNotFound, "SUPPLIER_NOT_FOUND", err.Error(), nil)
	case errors.Is(err, domain.ErrReplenishmentSelfDecision):
		response.Error(w, r, http.StatusForbidden, "MAKER_CHECKER_VIOLATION", err.Error(), nil)
	case errors.Is(err, domain.ErrReplenishmentCancelForbidden):
		response.Error(w, r, http.StatusForbidden, "REPLENISHMENT_CANCEL_FORBIDDEN", err.Error(), nil)
	case errors.Is(err, domain.ErrReplenishmentState):
		response.Error(w, r, http.StatusConflict, "INVALID_REPLENISHMENT_STATE", err.Error(), nil)
	case errors.Is(err, domain.ErrReplenishmentAlreadyOpen):
		response.Error(w, r, http.StatusConflict, "REPLENISHMENT_ALREADY_OPEN", err.Error(), nil)
	default:
		dependency.WriteFailure(w, r, err, "Failed to process the replenishment request")
	}
}

func registerReplenishmentRoutes(mux *http.ServeMux, repo *repository.InventoryRepository, defaultReorderLevel int64) {
	guard := func(h http.HandlerFunc, roles ...string) http.Handler {
		return auth.RequireAuth(auth.RequireRole(roles...)(h))
	}
	reader := func(h http.HandlerFunc) http.Handler {
		return guard(h, "PROCUREMENT", "PROCUREMENT_MGR", "WAREHOUSE_MGR", "WAREHOUSE_STAFF", "OPS_MGR", "OPS_DIRECTOR", "FINANCE_MGR", "ADMIN")
	}
	raiser := func(h http.HandlerFunc) http.Handler {
		return guard(h, "PROCUREMENT", "PROCUREMENT_MGR", "WAREHOUSE_MGR", "WAREHOUSE_STAFF", "OPS_MGR", "ADMIN")
	}
	approver := func(h http.HandlerFunc) http.Handler {
		return guard(h, replenishmentApproverRoles...)
	}
	orderer := func(h http.HandlerFunc) http.Handler {
		return guard(h, "PROCUREMENT", "PROCUREMENT_MGR", "WAREHOUSE_MGR", "OPS_MGR", "ADMIN")
	}

	canceller := func(h http.HandlerFunc) http.Handler {
		return guard(h, "PROCUREMENT", "PROCUREMENT_MGR", "WAREHOUSE_MGR", "WAREHOUSE_STAFF", "OPS_MGR", "OPS_DIRECTOR", "FINANCE_MGR", "ADMIN")
	}

	allowWarehouse := func(w http.ResponseWriter, r *http.Request, warehouseID string, crossRoles []string) bool {
		claims, _ := auth.ClaimsFrom(r.Context())
		if !canAccessProcurementWarehouse(claims, warehouseID, crossRoles...) {
			auth.ForbiddenWarehouse(w, r)
			return false
		}
		return true
	}
	allowRequest := func(w http.ResponseWriter, r *http.Request, crossRoles []string) (*auth.Claims, bool) {
		current, found, err := repo.GetReplenishmentRequest(r.Context(), r.PathValue("requestId"))
		if err == nil && !found {
			err = domain.ErrReplenishmentNotFound
		}
		if err != nil {
			writeReplenishmentError(w, r, err)
			return nil, false
		}
		if !allowWarehouse(w, r, current.WarehouseID, crossRoles) {
			return nil, false
		}
		claims, _ := auth.ClaimsFrom(r.Context())
		return claims, true
	}

	mux.Handle("GET /api/v1/admin/procurement/low-stock", reader(func(w http.ResponseWriter, r *http.Request) {
		warehouseID := strings.TrimSpace(r.URL.Query().Get("warehouseId"))
		if warehouseID == "" {
			validationError(w, r, "warehouseId is required")
			return
		}
		if !allowWarehouse(w, r, warehouseID, procurementReadCrossRoles) {
			return
		}
		items, err := repo.ListLowStock(r.Context(), warehouseID, defaultReorderLevel)
		if err != nil {
			writeReplenishmentError(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "Low stock retrieved", items, nil)
	}))

	mux.Handle("PUT /api/v1/admin/procurement/reorder-levels", raiser(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			WarehouseID  string `json:"warehouseId"`
			SkuID        string `json:"skuId"`
			ReorderLevel *int64 `json:"reorderLevel"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		req.WarehouseID, req.SkuID = strings.TrimSpace(req.WarehouseID), strings.TrimSpace(req.SkuID)
		if req.WarehouseID == "" || req.SkuID == "" || req.ReorderLevel == nil || *req.ReorderLevel < 0 || *req.ReorderLevel > domain.MaxReorderLevel {
			validationError(w, r, "warehouseId, skuId and a reorderLevel between 0 and 1000000 are required")
			return
		}
		if !allowWarehouse(w, r, req.WarehouseID, procurementCreatorCrossRoles) {
			return
		}
		claims, _ := auth.ClaimsFrom(r.Context())
		if err := repo.SetReorderLevel(r.Context(), req.WarehouseID, req.SkuID, *req.ReorderLevel, claims.UserID); err != nil {
			writeReplenishmentError(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "Reorder level saved", req, nil)
	}))

	mux.Handle("GET "+replenishmentPath, reader(func(w http.ResponseWriter, r *http.Request) {
		warehouseID := strings.TrimSpace(r.URL.Query().Get("warehouseId"))
		status := strings.TrimSpace(r.URL.Query().Get("status"))
		if warehouseID != "" && !allowWarehouse(w, r, warehouseID, procurementReadCrossRoles) {
			return
		}
		claims, _ := auth.ClaimsFrom(r.Context())
		list, err := repo.ListReplenishmentRequests(r.Context(), procurementWarehouseFilter(claims, warehouseID, procurementReadCrossRoles...), status)
		if err != nil {
			writeReplenishmentError(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "Replenishment requests retrieved", list, nil)
	}))

	mux.Handle("POST "+replenishmentPath, raiser(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			WarehouseID string `json:"warehouseId"`
			SkuID       string `json:"skuId"`
			Quantity    int64  `json:"quantity"`
			Reason      string `json:"reason"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		req.WarehouseID, req.SkuID, req.Reason = strings.TrimSpace(req.WarehouseID), strings.TrimSpace(req.SkuID), strings.TrimSpace(req.Reason)
		switch {
		case req.WarehouseID == "" || req.SkuID == "":
			validationError(w, r, "warehouseId and skuId are required")
			return
		case req.Quantity <= 0 || req.Quantity > domain.MaxReplenishmentQuantity:
			validationError(w, r, "quantity must be between 1 and 1000000")
			return
		case req.Reason == "" || len(req.Reason) > maxReasonLength:
			validationError(w, r, "reason is required (at most 500 characters)")
			return
		}
		if !allowWarehouse(w, r, req.WarehouseID, procurementCreatorCrossRoles) {
			return
		}
		claims, _ := auth.ClaimsFrom(r.Context())
		created, err := repo.CreateReplenishmentRequest(r.Context(), domain.ReplenishmentRequest{
			WarehouseID: req.WarehouseID, SkuID: req.SkuID, Quantity: req.Quantity, Reason: req.Reason, RequestedBy: claims.UserID,
		})
		if err != nil {
			writeReplenishmentError(w, r, err)
			return
		}
		response.JSON(w, http.StatusCreated, "Replenishment request raised", created, nil)
	}))

	decide := func(decision, message string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Note string `json:"note"`
			}
			if !request.DecodeJSON(w, r, &req) {
				return
			}
			note := strings.TrimSpace(req.Note)
			if len(note) > maxReasonLength {
				validationError(w, r, "note must be at most 500 characters")
				return
			}
			claims, ok := allowRequest(w, r, procurementApproverCrossRoles)
			if !ok {
				return
			}
			decided, err := repo.DecideReplenishmentRequest(r.Context(), r.PathValue("requestId"), claims.UserID, decision, note)
			if err != nil {
				writeReplenishmentError(w, r, err)
				return
			}
			response.JSON(w, http.StatusOK, message, decided, nil)
		}
	}
	mux.Handle("POST "+replenishmentPath+"/{requestId}/approve", approver(decide(domain.ReplenishmentApproved, "Replenishment request approved")))
	mux.Handle("POST "+replenishmentPath+"/{requestId}/reject", approver(decide(domain.ReplenishmentRejected, "Replenishment request rejected")))

	mux.Handle("POST "+replenishmentPath+"/{requestId}/cancel", canceller(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Reason string `json:"reason"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		reason := strings.TrimSpace(req.Reason)
		if reason == "" || len(reason) > maxReasonLength {
			validationError(w, r, "reason is required (at most 500 characters)")
			return
		}
		claims, _ := auth.ClaimsFrom(r.Context())
		isApprover := slices.ContainsFunc(claims.Roles, func(role string) bool { return slices.Contains(replenishmentApproverRoles, role) })
		crossRoles := procurementCreatorCrossRoles
		if isApprover {
			crossRoles = procurementApproverCrossRoles
		}
		if _, ok := allowRequest(w, r, crossRoles); !ok {
			return
		}
		cancelled, err := repo.CancelReplenishmentRequest(r.Context(), r.PathValue("requestId"), claims.UserID, reason, isApprover)
		if err != nil {
			writeReplenishmentError(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "Replenishment request cancelled", cancelled, nil)
	}))

	mux.Handle("POST "+replenishmentPath+"/{requestId}/purchase-order", orderer(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			SupplierID  string `json:"supplierId"`
			UnitCostVND *int64 `json:"unitCostVnd"`
			Notes       string `json:"notes"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		supplierID := strings.TrimSpace(req.SupplierID)
		if supplierID == "" || req.UnitCostVND == nil || *req.UnitCostVND < 0 || *req.UnitCostVND > domain.MaxUnitCostVND {
			validationError(w, r, "supplierId and a unitCostVnd between 0 and 1000000000 are required")
			return
		}
		claims, ok := allowRequest(w, r, procurementCreatorCrossRoles)
		if !ok {
			return
		}
		ordered, err := repo.OrderReplenishmentRequest(r.Context(), r.PathValue("requestId"), domain.ReplenishmentOrder{
			SupplierID: supplierID, UnitCostVND: *req.UnitCostVND, Notes: strings.TrimSpace(req.Notes), CreatedBy: claims.UserID,
		})
		if err != nil {
			writeReplenishmentError(w, r, err)
			return
		}
		response.JSON(w, http.StatusCreated, "Purchase order created from the replenishment request", ordered, nil)
	}))
}
