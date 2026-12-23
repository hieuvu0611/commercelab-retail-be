package main

import (
	"errors"
	"log"
	"net/http"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/request"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/checkout"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/orders"
)

type exchangeView struct {
	OrderID string `json:"orderId"`
	Status  string `json:"status"`
}

func registerExchangeRoutes(mux *http.ServeMux, svc *checkout.Service) {
	mux.Handle("POST /api/v1/orders/internal/exchanges", internalauth.Require(createExchange(svc)))
}

func createExchange(svc *checkout.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ReturnID        string `json:"returnId"`
			OriginalOrderID string `json:"originalOrderId"`
			WarehouseID     string `json:"warehouseId"`
			Attempt         int    `json:"attempt"`
			Items           []struct {
				SkuID         string `json:"skuId"`
				ReplacesSkuID string `json:"replacesSkuId"`
				Quantity      int64  `json:"quantity"`
			} `json:"items"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		items := make([]checkout.ExchangeItem, len(req.Items))
		for i, it := range req.Items {
			items[i] = checkout.ExchangeItem{SkuID: it.SkuID, ReplacesSkuID: it.ReplacesSkuID, Quantity: it.Quantity}
		}
		o, err := svc.CreateExchange(r.Context(), checkout.ExchangeInput{ReturnID: req.ReturnID, OriginalOrderID: req.OriginalOrderID,
			WarehouseID: req.WarehouseID, Attempt: req.Attempt, Items: items})
		if err != nil {
			writeExchangeError(w, r, err)
			return
		}
		response.JSON(w, http.StatusCreated, "Replacement order created", exchangeView{OrderID: o.OrderID, Status: o.Status}, nil)
	}
}

func writeExchangeError(w http.ResponseWriter, r *http.Request, err error) {
	refuse := func(code, message string) {
		response.Error(w, r, http.StatusConflict, code, message, nil)
	}
	switch {
	case errors.Is(err, orders.ErrNotFound):
		response.Error(w, r, http.StatusNotFound, "ORDER_NOT_FOUND", "Order not found", nil)
	case errors.Is(err, checkout.ErrExchangePriceMismatch):
		refuse("EXCHANGE_PRICE_MISMATCH", "The replacement must have the same price as the original unit")
	case errors.Is(err, checkout.ErrInvalidSKU):
		refuse("EXCHANGE_SKU_UNKNOWN", "Unknown or unpriced replacement SKU")
	case errors.Is(err, checkout.ErrOutOfStock):
		refuse("INSUFFICIENT_STOCK", "The replacement is out of stock in this warehouse")
	case errors.Is(err, checkout.ErrExchangeInvalid):
		refuse("EXCHANGE_INVALID", err.Error())
	case errors.Is(err, checkout.ErrExchangeFailed):
		refuse("EXCHANGE_FAILED", "The replacement order could not be created")
	case errors.Is(err, checkout.ErrExchangeInProgress):
		refuse("EXCHANGE_IN_PROGRESS", "The replacement order is still being created; try again shortly")
	case dependency.IsUnavailable(err):
		dependency.WriteUnavailable(w, r, err)
	default:
		log.Printf("[order] exchange failed: %v", err)
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error", nil)
	}
}
