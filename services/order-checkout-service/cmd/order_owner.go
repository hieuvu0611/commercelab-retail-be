package main

import (
	"errors"
	"net/http"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/checkout"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/orders"
)

type orderOwner struct {
	UserID        string `json:"userId"`
	PaymentMethod string `json:"paymentMethod"`
	Channel       string `json:"channel"`
}

func getOrderOwner(svc *checkout.Service) http.HandlerFunc {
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
		response.JSON(w, http.StatusOK, "Order owner", orderOwner{UserID: o.UserID, PaymentMethod: o.PaymentMethod, Channel: o.Channel}, nil)
	}
}
