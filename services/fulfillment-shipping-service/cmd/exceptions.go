package main

import (
	"net/http"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/request"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/fulfillment-shipping-service/internal/shipment"
	"github.com/hieuvu0611/commercelab-retail-be/services/fulfillment-shipping-service/internal/timeline"
)

// reportShortage is the pick shortfall (B04): the parcel is blocked, an exception case opens for Support and
// Operations, and the SKU counts as blocked in that warehouse while the case is open. Dispatch is never reported.
func reportShortage(d Deps) func(http.ResponseWriter, *http.Request, shipment.Shipment) {
	return func(w http.ResponseWriter, r *http.Request, s shipment.Shipment) {
		var req struct {
			SkuID    string `json:"skuId"`
			Quantity int64  `json:"quantity"`
			Reason   string `json:"reason"`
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
		next, err := s.ReportShortage(req.SkuID, req.Quantity, req.Reason, d.now())
		if err != nil {
			writeStepError(w, r, err)
			return
		}
		c := shipment.NewCase(next, shipment.CasePickShortage, req.SkuID, req.Quantity, next.FailureReason, d.now())
		opts := shipment.SaveOptions{Case: &c, Events: nil}
		opts.Events = append(opts.Events, caseOpenedEvent(c, d))
		if err := d.Shipments.SaveWith(r.Context(), next, s.Version, opts); err != nil {
			writeStoreError(w, r, err)
			return
		}
		d.record(r, next, timeline.TypePickBlocked, next.FailureReason)
		response.JSON(w, http.StatusOK, "Shortage reported", viewOf(next), nil)
	}
}
