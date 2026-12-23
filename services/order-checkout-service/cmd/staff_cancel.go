package main

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/request"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/checkout"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/orders"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/saga"
)

const maxCancelNoteLength = 200

var staffCancelReasons = []string{"CUSTOMER_REQUEST", "CUSTOMER_REFUSED", "SELLER_FAULT", "STOCK_SHORTAGE"}

type internalOrderDetail struct {
	orderDetail
	CustomerID string `json:"customerId"`
}

func registerStaffCancelRoutes(mux *http.ServeMux, svc *checkout.Service) {
	mux.Handle("POST /api/v1/admin/orders/{orderId}/cancel",
		auth.RequireAuth(auth.RequireRole(roleSupportAgent, roleSupportLead, roleOpsMgr)(cancelOrderByStaff(svc))))
	mux.Handle("GET /api/v1/orders/internal/{orderId}", internalauth.Require(getInternalOrder(svc)))
}

func cancelOrderByStaff(svc *checkout.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ReasonCode string `json:"reasonCode"`
			Note       string `json:"note"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		if !slices.Contains(staffCancelReasons, req.ReasonCode) {
			response.Error(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "The request has invalid fields",
				map[string][]string{"reasonCode": {"reasonCode must be one of " + strings.Join(staffCancelReasons, ", ")}})
			return
		}
		if utf8.RuneCountInString(req.Note) > maxCancelNoteLength {
			response.Error(w, r, http.StatusBadRequest, "VALIDATION_FAILED", "The request has invalid fields",
				map[string][]string{"note": {"note is at most 200 characters"}})
			return
		}
		claims, _ := auth.ClaimsFrom(r.Context())
		o, err := svc.CancelByStaff(r.Context(), r.PathValue("orderId"),
			checkout.StaffCancellation{ActorID: claims.UserID, ReasonCode: req.ReasonCode, Note: req.Note})
		if err != nil {
			writeCancelError(w, r, err)
			return
		}
		status, message := http.StatusOK, "Order cancelled"
		if o.Status == string(saga.StateCancelRequested) {
			status, message = http.StatusAccepted, "Cancellation requested. Waiting for the warehouse to confirm it stopped the parcel."
		}
		response.JSON(w, status, message, cancelView{OrderID: o.OrderID, Status: o.Status, PaymentStatus: o.PaymentStatus, RefundObligation: refundOf(o)}, nil)
	}
}

func getInternalOrder(svc *checkout.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		o, err := svc.Orders.Get(r.Context(), r.PathValue("orderId"))
		if errors.Is(err, orders.ErrNotFound) {
			response.Error(w, r, http.StatusNotFound, "ORDER_NOT_FOUND", "Order not found", nil)
			return
		}
		if err != nil {
			writeReadError(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "Order", internalOrderDetail{orderDetail: detailOf(r, svc, o), CustomerID: o.UserID}, nil)
	}
}
