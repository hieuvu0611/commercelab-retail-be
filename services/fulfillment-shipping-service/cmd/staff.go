package main

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/period"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/request"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/fulfillment-shipping-service/internal/shipment"
	"github.com/hieuvu0611/commercelab-retail-be/services/fulfillment-shipping-service/internal/timeline"
)

const (
	defaultPageSize = 20
	maxPageSize     = 100
)

// itemView is one line of the pick list.
type itemView struct {
	SkuID             string `json:"skuId"`
	Quantity          int64  `json:"quantity"`
	PickedQuantity    int64  `json:"pickedQuantity"`
	DeliveredQuantity int64  `json:"deliveredQuantity"`
}

// shipmentView is what staff see of a parcel.
type shipmentView struct {
	ShipmentID         string     `json:"shipmentId"`
	OrderID            string     `json:"orderId"`
	WarehouseID        string     `json:"warehouseId"`
	ParcelIndex        int        `json:"parcelIndex,omitempty"`
	TotalParcels       int        `json:"totalParcels,omitempty"`
	PaymentMethod      string     `json:"paymentMethod,omitempty"`
	CodAmountToCollect int64      `json:"codAmountToCollect,omitempty"`
	Status             string     `json:"status"`
	Version            int64      `json:"version"`
	Items              []itemView `json:"items"`
	HandedOverAt       *time.Time `json:"handedOverAt,omitempty"`
	StopRequestedAt    *time.Time `json:"stopRequestedAt"`
	StopConfirmedAt    *time.Time `json:"stopConfirmedAt,omitempty"`
	DeliveredAt        *time.Time `json:"deliveredAt,omitempty"`
	ReturnWindowEndsAt *time.Time `json:"returnWindowEndsAt,omitempty"`
	FailureReason      string     `json:"failureReason,omitempty"`
	StopAllowed        bool       `json:"stopAllowed,omitempty"`
	DueAt              time.Time  `json:"dueAt"`
	CreatedAt          time.Time  `json:"createdAt"`
	UpdatedAt          time.Time  `json:"updatedAt"`
}

func viewOf(s shipment.Shipment) shipmentView {
	v := shipmentView{ShipmentID: s.ShipmentID, OrderID: s.OrderID, WarehouseID: s.WarehouseID,
		ParcelIndex: s.ParcelIndex, TotalParcels: s.TotalParcels,
		PaymentMethod: s.PaymentMethod, CodAmountToCollect: s.CodAmountToCollect, Status: string(s.Status),
		Version: s.Version, HandedOverAt: s.HandedOverAt, StopRequestedAt: s.StopRequestedAt, StopConfirmedAt: s.StopConfirmedAt, DeliveredAt: s.DeliveredAt, ReturnWindowEndsAt: s.ReturnWindowEndsAt, FailureReason: s.FailureReason, Items: make([]itemView, len(s.Items)), DueAt: s.DueAt, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt}
	for i, it := range s.Items {
		v.Items[i] = itemView{SkuID: it.SkuID, Quantity: it.Quantity, PickedQuantity: it.PickedQuantity, DeliveredQuantity: it.DeliveredQuantity}
	}
	return v
}

var knownStatuses = map[shipment.Status]bool{
	shipment.StatusPendingPick: true, shipment.StatusPicking: true, shipment.StatusPacked: true, shipment.StatusPickBlocked: true,
	shipment.StatusHandedOver: true, shipment.StatusInTransit: true, shipment.StatusDelivered: true,
	shipment.StatusDeliveryFailed: true, shipment.StatusPartiallyDelivered: true, shipment.StatusStoppedForCancel: true,
	shipment.StatusReturnToSender: true, shipment.StatusReturnedToWarehouse: true,
}

func badParam(w http.ResponseWriter, r *http.Request, name, msg string) {
	response.Error(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "The request has invalid parameters", map[string][]string{name: {msg}})
}

func badField(w http.ResponseWriter, r *http.Request, name, msg string) {
	response.Error(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "The request is invalid", map[string][]string{name: {msg}})
}

// registerStaffRoutes serves the warehouse screens: queue, pick list, scan and pack. Only warehouse staff and
// managers get in, and only for shipments of a warehouse their token covers.
func registerStaffRoutes(mux *http.ServeMux, d Deps) {
	staff := func(h http.HandlerFunc) http.Handler {
		return auth.RequireAuth(auth.RequireRole("WAREHOUSE_STAFF", "WAREHOUSE_MGR")(h))
	}
	shipmentReader := func(h http.HandlerFunc) http.Handler {
		return auth.RequireAuth(auth.RequireRole("WAREHOUSE_STAFF", "WAREHOUSE_MGR", "DELIVERY_COORD", "OPS_MGR")(h))
	}
	mux.Handle("GET /api/v1/admin/shipments", shipmentReader(listShipments(d)))
	mux.Handle("GET /api/v1/shipments/internal", internalauth.Require(listShipments(d)))
	mux.Handle("GET /api/v1/shipments/internal/metrics", internalauth.Require(deliveryMetrics(d)))
	registerInternalCaseRoutes(mux, d.Shipments)
	registerReturnRoutes(mux, d)
	mux.Handle("GET /api/v1/shipments/internal/orders/{orderId}", internalauth.Require(listOrderShipments(d)))
	mux.Handle("GET /api/v1/admin/orders/{orderId}/shipments", auth.RequireAuth(auth.RequireRole("WAREHOUSE_STAFF", "WAREHOUSE_MGR", "DELIVERY_COORD", "OPS_MGR", "CSKH", "SUPPORT_AGENT", "SUPPORT_LEAD", "FINANCE", "FINANCE_MGR")(listOrderShipments(d))))
	mux.Handle("GET /api/v1/admin/shipments/{shipmentId}", shipmentReader(withShipment(d, deliveryCrossRoles, func(w http.ResponseWriter, r *http.Request, s shipment.Shipment) {
		view := viewOf(s)
		if s.Status == shipment.StatusPickBlocked && s.TotalParcels > 1 {
			sent, err := siblingSent(r, d, s)
			if err != nil {
				writeStoreError(w, r, err)
				return
			}
			view.StopAllowed = sent
		}
		response.JSON(w, http.StatusOK, "Shipment", view, nil)
	})))
	mux.Handle("POST /api/v1/admin/shipments/{shipmentId}/scan", staff(withShipment(d, nil, scanLine(d))))
	mux.Handle("POST /api/v1/admin/shipments/{shipmentId}/pack", staff(withShipment(d, nil, packParcel(d))))
	mux.Handle("POST /api/v1/admin/shipments/{shipmentId}/report-shortage", staff(withShipment(d, nil, reportShortage(d))))
	mux.Handle("POST /api/v1/admin/shipments/{shipmentId}/handover", staff(withShipment(d, nil, handoverParcel(d))))
	mux.Handle("POST /api/v1/admin/shipments/{shipmentId}/confirm-stop", staff(withShipment(d, nil, confirmStop(d))))
	deliverStaff := func(h http.HandlerFunc) http.Handler {
		return auth.RequireAuth(auth.RequireRole("WAREHOUSE_STAFF", "WAREHOUSE_MGR", "DELIVERY_COORD", "OPS_MGR")(h))
	}
	mux.Handle("POST /api/v1/admin/shipments/{shipmentId}/deliver", deliverStaff(withShipment(d, deliveryCrossRoles, markDeliveredStaff(d))))
	mux.Handle("POST /api/v1/admin/shipments/{shipmentId}/delivery-failed", deliverStaff(withShipment(d, deliveryCrossRoles, markDeliveryFailedStaff(d))))
}

var deliveryCrossRoles = []string{"DELIVERY_COORD", "OPS_MGR"}

func deliveryMetrics(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		now := time.Now()
		metrics, err := d.Shipments.DeliveryMetrics(r.Context(), period.Since(r.URL.Query().Get("period"), now), now)
		if err != nil {
			writeStoreError(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "Delivery metrics", metrics, nil)
	}
}

func listShipments(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		claims, _ := auth.ClaimsFrom(r.Context())
		q := r.URL.Query()
		f := shipment.Filter{Status: shipment.Status(q.Get("status"))}
		if f.Status != "" && !knownStatuses[f.Status] {
			badParam(w, r, "status", "status is not a shipment status")
			return
		}
		if claims == nil {
			f.AllWarehouses = true
		} else {
			f.Warehouses = claims.WarehouseScopes
			for _, scope := range claims.WarehouseScopes {
				f.AllWarehouses = f.AllWarehouses || scope == auth.AllWarehouses
			}
			if !hasScopedWarehouseRole(claims) {
				f.AllWarehouses = f.AllWarehouses || slices.ContainsFunc(deliveryCrossRoles, claims.HasRole)
			}
		}
		page, limit := 1, defaultPageSize
		var err error
		if v := q.Get("page"); v != "" {
			if page, err = strconv.Atoi(v); err != nil || page < 1 {
				badParam(w, r, "page", "page must be a positive integer")
				return
			}
		}
		if v := q.Get("limit"); v != "" {
			if limit, err = strconv.Atoi(v); err != nil || limit < 1 || limit > maxPageSize {
				badParam(w, r, "limit", "limit must be between 1 and 100")
				return
			}
		}
		f.Offset, f.Limit = (page-1)*limit, limit
		list, total, err := d.Shipments.List(r.Context(), f)
		if err != nil {
			writeStoreError(w, r, err)
			return
		}
		views := make([]shipmentView, len(list))
		for i, s := range list {
			views[i] = viewOf(s)
		}
		response.JSON(w, http.StatusOK, "Shipments", views,
			&response.Metadata{Total: int64(total), Page: page, PageCount: (total + limit - 1) / limit, Limit: limit})
	}
}

func listOrderShipments(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		orderID := r.PathValue("orderId")
		var list []shipment.Shipment
		var err error
		if mp, ok := d.Shipments.(shipment.MultiParcelStore); ok {
			list, err = mp.ListByOrder(r.Context(), orderID)
		} else {
			var s shipment.Shipment
			s, err = d.Shipments.GetByOrder(r.Context(), orderID)
			if err == nil {
				list = []shipment.Shipment{s}
			}
		}
		if errors.Is(err, shipment.ErrNotFound) {
			response.JSON(w, http.StatusOK, "Order shipments", []shipmentView{}, nil)
			return
		}
		if err != nil {
			writeStoreError(w, r, err)
			return
		}
		claims, _ := auth.ClaimsFrom(r.Context())
		views := make([]shipmentView, 0, len(list))
		orderShipmentsCrossRoles := []string{"DELIVERY_COORD", "OPS_MGR", "CSKH", "SUPPORT_AGENT", "SUPPORT_LEAD", "FINANCE", "FINANCE_MGR"}
		for _, s := range list {
			if claims == nil || canAccessShipmentWarehouse(claims, s.WarehouseID, orderShipmentsCrossRoles...) {
				views = append(views, viewOf(s))
			}
		}
		response.JSON(w, http.StatusOK, "Order shipments", views, nil)
	}
}

func hasScopedWarehouseRole(claims *auth.Claims) bool {
	if claims == nil {
		return false
	}
	if !claims.HasRole("WAREHOUSE_STAFF") && !claims.HasRole("WAREHOUSE_MGR") {
		return false
	}
	return !auth.CanAccessWarehouse(claims, auth.AllWarehouses)
}

func canAccessShipmentWarehouse(claims *auth.Claims, warehouseID string, crossWarehouseRoles ...string) bool {
	if claims == nil {
		return false
	}
	if auth.CanAccessWarehouse(claims, warehouseID) {
		return true
	}
	if hasScopedWarehouseRole(claims) {
		return false
	}
	for _, role := range crossWarehouseRoles {
		if claims.HasRole(role) {
			return true
		}
	}
	return false
}

// withShipment loads the shipment of the path and refuses callers whose token does not cover its warehouse.
func withShipment(d Deps, crossWarehouseRoles []string, next func(http.ResponseWriter, *http.Request, shipment.Shipment)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s, err := d.Shipments.Get(r.Context(), r.PathValue("shipmentId"))
		if errors.Is(err, shipment.ErrNotFound) {
			response.Error(w, r, http.StatusNotFound, "SHIPMENT_NOT_FOUND", "Shipment not found", nil)
			return
		}
		if err != nil {
			writeStoreError(w, r, err)
			return
		}
		claims, _ := auth.ClaimsFrom(r.Context())
		if !canAccessShipmentWarehouse(claims, s.WarehouseID, crossWarehouseRoles...) {
			auth.ForbiddenWarehouse(w, r)
			return
		}
		next(w, r, s)
	}
}

// versionGuard answers 409 when the caller saw an older version than the stored one.
func versionGuard(w http.ResponseWriter, r *http.Request, s shipment.Shipment, seen *int64) bool {
	if seen != nil && *seen != s.Version {
		writeStale(w, r)
		return false
	}
	return true
}

func writeStale(w http.ResponseWriter, r *http.Request) {
	response.Error(w, r, http.StatusConflict, "STALE_VERSION", "The shipment was changed by someone else; reload it and try again", nil)
}

func scanLine(d Deps) func(http.ResponseWriter, *http.Request, shipment.Shipment) {
	return func(w http.ResponseWriter, r *http.Request, s shipment.Shipment) {
		var req struct {
			SkuID    string `json:"skuId"`
			Quantity int64  `json:"quantity"`
			Version  *int64 `json:"version"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		if req.SkuID == "" {
			badField(w, r, "skuId", "skuId is required")
			return
		}
		if !versionGuard(w, r, s, req.Version) {
			return
		}
		next, err := s.Scan(req.SkuID, req.Quantity, d.now())
		if !saveStep(w, r, d, s, next, err) {
			return
		}
		if s.Status == shipment.StatusPendingPick {
			d.record(r, next, timeline.TypePickingStarted, "")
		}
		response.JSON(w, http.StatusOK, "Line scanned", viewOf(next), nil)
	}
}

func packParcel(d Deps) func(http.ResponseWriter, *http.Request, shipment.Shipment) {
	return func(w http.ResponseWriter, r *http.Request, s shipment.Shipment) {
		var req struct {
			Version *int64 `json:"version"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		if !versionGuard(w, r, s, req.Version) {
			return
		}
		next, err := s.Pack(d.now())
		if !saveStep(w, r, d, s, next, err) {
			return
		}
		if next.Version != s.Version {
			d.record(r, next, timeline.TypePacked, "")
		}
		response.JSON(w, http.StatusOK, "Parcel packed", viewOf(next), nil)
	}
}

// saveStep stores next when the domain step succeeded and writes the error response otherwise. A step that
// changed nothing (a repeated pack) is not stored again.
func saveStep(w http.ResponseWriter, r *http.Request, d Deps, cur, next shipment.Shipment, stepErr error) bool {
	if stepErr != nil {
		writeStepError(w, r, stepErr)
		return false
	}
	if next.Version == cur.Version {
		return true
	}
	if err := d.Shipments.Save(r.Context(), next, cur.Version); err != nil {
		writeStoreError(w, r, err)
		return false
	}
	return true
}

func writeStepError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, shipment.ErrSkuNotOnPickList):
		response.Error(w, r, http.StatusUnprocessableEntity, "SKU_NOT_ON_PICK_LIST", err.Error(), nil)
	case errors.Is(err, shipment.ErrQuantityExceedsOrder):
		response.Error(w, r, http.StatusUnprocessableEntity, "QUANTITY_EXCEEDS_ORDER", err.Error(), nil)
	case errors.Is(err, shipment.ErrInvalidQuantity):
		badField(w, r, "quantity", "quantity must be a positive whole number")
	case errors.Is(err, shipment.ErrNotPickable):
		response.Error(w, r, http.StatusConflict, "SHIPMENT_NOT_PICKABLE", err.Error(), nil)
	case errors.Is(err, shipment.ErrInvalid):
		badField(w, r, "reason", "reason is required (at most 255 characters)")
	case errors.Is(err, shipment.ErrHandoverNotAllowed):
		response.Error(w, r, http.StatusConflict, "HANDOVER_NOT_ALLOWED", err.Error(), nil)
	case errors.Is(err, shipment.ErrNoStopRequest):
		response.Error(w, r, http.StatusConflict, "NO_STOP_REQUEST", err.Error(), nil)
	case errors.Is(err, shipment.ErrAlreadyHandedOver):
		response.Error(w, r, http.StatusConflict, "HANDOVER_ALREADY_DONE", err.Error(), nil)
	case errors.Is(err, shipment.ErrNotReturning):
		response.Error(w, r, http.StatusConflict, "SHIPMENT_NOT_RETURNING", err.Error(), nil)
	case errors.Is(err, shipment.ErrNotDispatched):
		response.Error(w, r, http.StatusConflict, "SHIPMENT_NOT_DISPATCHED", err.Error(), nil)
	case errors.Is(err, shipment.ErrPickIncomplete):
		response.Error(w, r, http.StatusConflict, "PICK_INCOMPLETE", err.Error(), nil)
	default:
		dependency.WriteFailure(w, r, err, "The request could not be processed")
	}
}

func writeStoreError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case dependency.IsUnavailable(err):
		dependency.WriteUnavailable(w, r, err)
	case errors.Is(err, shipment.ErrStaleVersion):
		writeStale(w, r)
	case errors.Is(err, shipment.ErrNotFound):
		response.Error(w, r, http.StatusNotFound, "SHIPMENT_NOT_FOUND", "Shipment not found", nil)
	default:
		dependency.WriteFailure(w, r, err, "The request could not be processed")
	}
}

func markDeliveredStaff(d Deps) func(http.ResponseWriter, *http.Request, shipment.Shipment) {
	return func(w http.ResponseWriter, r *http.Request, s shipment.Shipment) {
		var req struct {
			Version *int64 `json:"version"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		if s.Status == shipment.StatusDelivered {
			response.JSON(w, http.StatusOK, "Shipment delivered", viewOf(s), nil)
			return
		}
		if !versionGuard(w, r, s, req.Version) {
			return
		}
		next, err := s.MarkDelivered(d.now())
		if errors.Is(err, shipment.ErrNotDispatched) {
			response.Error(w, r, http.StatusConflict, "SHIPMENT_NOT_DISPATCHED", "The shipment must be handed over before delivery", nil)
			return
		}
		if err != nil {
			writeStepError(w, r, err)
			return
		}
		if next.Version == s.Version {
			response.JSON(w, http.StatusOK, "Shipment unchanged", viewOf(s), nil)
			return
		}
		opts := changeOptions(next, d, 0)
		if err := d.Shipments.SaveWith(r.Context(), next, s.Version, opts); err != nil {
			writeStoreError(w, r, err)
			return
		}
		d.record(r, next, timeline.TypeDelivered, "")
		response.JSON(w, http.StatusOK, "Shipment delivered", viewOf(next), nil)
	}
}

func markDeliveryFailedStaff(d Deps) func(http.ResponseWriter, *http.Request, shipment.Shipment) {
	return func(w http.ResponseWriter, r *http.Request, s shipment.Shipment) {
		var req struct {
			Version *int64 `json:"version"`
			Reason  string `json:"reason"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		if s.Status == shipment.StatusDeliveryFailed || s.Status == shipment.StatusReturnToSender || s.Status == shipment.StatusReturnedToWarehouse {
			response.JSON(w, http.StatusOK, "Shipment delivery failure already recorded", viewOf(s), nil)
			return
		}
		if !versionGuard(w, r, s, req.Version) {
			return
		}
		reason := strings.TrimSpace(req.Reason)
		if reason == "" {
			reason = "Carrier delivery failed"
		}
		next, err := s.MarkDeliveryFailed(reason, d.now())
		if errors.Is(err, shipment.ErrNotDispatched) {
			response.Error(w, r, http.StatusConflict, "SHIPMENT_NOT_DISPATCHED", "The shipment must be handed over before marking delivery failed", nil)
			return
		}
		if err != nil {
			writeStepError(w, r, err)
			return
		}
		if next.Version == s.Version {
			response.JSON(w, http.StatusOK, "Shipment unchanged", viewOf(s), nil)
			return
		}
		opts := changeOptions(next, d, 0)
		if err := d.Shipments.SaveWith(r.Context(), next, s.Version, opts); err != nil {
			writeStoreError(w, r, err)
			return
		}
		d.record(r, next, timeline.TypeDeliveryFailed, next.FailureReason)
		response.JSON(w, http.StatusOK, "Shipment marked as delivery failed", viewOf(next), nil)
	}
}
