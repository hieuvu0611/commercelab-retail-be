package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/request"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/fulfillment-shipping-service/internal/inventory"
	"github.com/hieuvu0611/commercelab-retail-be/services/fulfillment-shipping-service/internal/shipment"
	"github.com/hieuvu0611/commercelab-retail-be/services/fulfillment-shipping-service/internal/timeline"
)

type returnStocker interface {
	ReceiveReturn(ctx context.Context, key, warehouseID, skuID string, quantity int64) error
	PassReturn(ctx context.Context, key, warehouseID, skuID string, quantity int64) error
	FailReturn(ctx context.Context, key, warehouseID, skuID string, quantity int64) error
}

type returnedLine struct {
	SkuID          string `json:"skuId"`
	PassedQuantity int64  `json:"passedQuantity"`
	FailedQuantity int64  `json:"failedQuantity"`
}

func registerReturnRoutes(mux *http.ServeMux, d Deps) {
	route := func(action string, roles, crossRoles []string, next func(Deps) func(http.ResponseWriter, *http.Request, shipment.Shipment)) {
		mux.Handle("POST /api/v1/admin/shipments/{shipmentId}/"+action,
			auth.RequireAuth(auth.RequireRole(roles...)(withShipment(d, crossRoles, next(d)))))
	}
	carrierRoles := []string{"DELIVERY_COORD", "OPS_MGR", "WAREHOUSE_MGR"}
	warehouseRoles := []string{"WAREHOUSE_STAFF", "WAREHOUSE_MGR"}
	route("redeliver", carrierRoles, deliveryCrossRoles, redeliverParcel)
	route("return-to-sender", carrierRoles, deliveryCrossRoles, returnToSender)
	route("receive-return", warehouseRoles, nil, receiveReturnedParcel)
	route("stop-blocked", warehouseRoles, nil, stopBlockedParcel)
}

func redeliverParcel(d Deps) func(http.ResponseWriter, *http.Request, shipment.Shipment) {
	return func(w http.ResponseWriter, r *http.Request, s shipment.Shipment) {
		var req struct {
			Version *int64 `json:"version"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		next := s
		if s.Status != shipment.StatusInTransit {
			if !versionGuard(w, r, s, req.Version) {
				return
			}
			var err error
			if next, err = s.Redeliver(d.now()); err != nil {
				writeStepError(w, r, err)
				return
			}
			if err := d.Shipments.Save(r.Context(), next, s.Version); err != nil {
				writeStoreError(w, r, err)
				return
			}
			d.record(r, next, timeline.TypeRedelivery, "")
		}
		if next.DeliveryAttempts > 1 {
			failed := next
			failed.DeliveryAttempts--
			caseID := shipment.NewCase(failed, shipment.CaseDeliveryFailed, "", 0, "", d.now()).CaseID
			if err := d.Shipments.CloseCase(r.Context(), caseID); err != nil {
				writeStoreError(w, r, err)
				return
			}
		}
		response.JSON(w, http.StatusOK, "Shipment is in transit again", viewOf(next), nil)
	}
}

func returnToSender(d Deps) func(http.ResponseWriter, *http.Request, shipment.Shipment) {
	return func(w http.ResponseWriter, r *http.Request, s shipment.Shipment) {
		var req struct {
			Version *int64 `json:"version"`
			Reason  string `json:"reason"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		if s.Status == shipment.StatusReturnToSender || s.Status == shipment.StatusReturnedToWarehouse {
			response.JSON(w, http.StatusOK, "Shipment is already returning", viewOf(s), nil)
			return
		}
		if !versionGuard(w, r, s, req.Version) {
			return
		}
		next, err := s.MarkReturnToSender(req.Reason, d.now())
		if err != nil {
			writeStepError(w, r, err)
			return
		}
		if err := d.Shipments.SaveWith(r.Context(), next, s.Version, changeOptions(next, d, 0)); err != nil {
			writeStoreError(w, r, err)
			return
		}
		d.record(r, next, timeline.TypeReturning, next.FailureReason)
		response.JSON(w, http.StatusOK, "Shipment is returning to the warehouse", viewOf(next), nil)
	}
}

func receiveReturnedParcel(d Deps) func(http.ResponseWriter, *http.Request, shipment.Shipment) {
	return func(w http.ResponseWriter, r *http.Request, s shipment.Shipment) {
		var req struct {
			Version *int64         `json:"version"`
			Lines   []returnedLine `json:"lines"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		if s.Status == shipment.StatusReturnedToWarehouse {
			response.JSON(w, http.StatusOK, "Returned parcel already received", viewOf(s), nil)
			return
		}
		if !versionGuard(w, r, s, req.Version) {
			return
		}
		next, err := s.ReceiveBack(d.now())
		if err != nil {
			writeStepError(w, r, err)
			return
		}
		lines, ok := matchReturnedLines(s, req.Lines)
		if !ok {
			badField(w, r, "lines", "passedQuantity plus failedQuantity must equal the undelivered units of every line")
			return
		}
		stock, ok := d.Stock.(returnStocker)
		if !ok {
			writeReturnStockError(w, r, errors.New("return stock is not configured"))
			return
		}
		if err := storeReturnedStock(r.Context(), stock, s, lines); err != nil {
			writeReturnStockError(w, r, err)
			return
		}
		if err := d.Shipments.Save(r.Context(), next, s.Version); err != nil {
			writeStoreError(w, r, err)
			return
		}
		d.record(r, next, timeline.TypeReturned, "")
		response.JSON(w, http.StatusOK, "Returned parcel received", viewOf(next), nil)
	}
}

func matchReturnedLines(s shipment.Shipment, lines []returnedLine) ([]returnedLine, bool) {
	bySku := make(map[string]returnedLine, len(lines))
	for _, line := range lines {
		if _, repeated := bySku[line.SkuID]; repeated || line.PassedQuantity < 0 || line.FailedQuantity < 0 {
			return nil, false
		}
		bySku[line.SkuID] = line
	}
	matched := make([]returnedLine, 0, len(s.Items))
	for _, it := range s.Items {
		outstanding := it.PickedQuantity - it.DeliveredQuantity
		line := bySku[it.SkuID]
		delete(bySku, it.SkuID)
		if line.PassedQuantity+line.FailedQuantity != outstanding {
			return nil, false
		}
		if outstanding > 0 {
			matched = append(matched, line)
		}
	}
	return matched, len(bySku) == 0
}

func storeReturnedStock(ctx context.Context, stock returnStocker, s shipment.Shipment, lines []returnedLine) error {
	for _, line := range lines {
		steps := []struct {
			name     string
			quantity int64
			run      func(context.Context, string, string, string, int64) error
		}{
			{"receive", line.PassedQuantity + line.FailedQuantity, stock.ReceiveReturn},
			{"pass", line.PassedQuantity, stock.PassReturn},
			{"fail", line.FailedQuantity, stock.FailReturn},
		}
		for _, step := range steps {
			if step.quantity == 0 {
				continue
			}
			key := s.ShipmentID + ":" + step.name + ":" + line.SkuID
			if err := step.run(ctx, key, s.WarehouseID, line.SkuID, step.quantity); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeReturnStockError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, inventory.ErrRejected):
		response.Error(w, r, http.StatusConflict, "INVENTORY_RETURN_REJECTED", "Inventory could not record the returned units", nil)
	case dependency.IsUnavailable(err):
		dependency.WriteUnavailable(w, r, err)
	default:
		response.Error(w, r, http.StatusBadGateway, "INVENTORY_UNAVAILABLE", "Inventory did not answer; the parcel was not received", nil)
	}
}

func siblingSent(r *http.Request, d Deps, s shipment.Shipment) (bool, error) {
	siblings, err := loadOrderShipments(r, d, s.OrderID)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(siblings, func(other shipment.Shipment) bool {
		return other.ShipmentID != s.ShipmentID && other.Dispatched()
	}), nil
}

func stopBlockedParcel(d Deps) func(http.ResponseWriter, *http.Request, shipment.Shipment) {
	return func(w http.ResponseWriter, r *http.Request, s shipment.Shipment) {
		var req struct {
			Version *int64 `json:"version"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		if s.Status != shipment.StatusStoppedForCancel {
			if !versionGuard(w, r, s, req.Version) {
				return
			}
			sent, err := siblingSent(r, d, s)
			if err != nil {
				writeStoreError(w, r, err)
				return
			}
			if s.Status != shipment.StatusPickBlocked || s.TotalParcels < 2 || !sent {
				response.Error(w, r, http.StatusConflict, "STOP_NOT_ALLOWED", "Only a blocked parcel of a split order whose other parcel has left can be stopped", nil)
				return
			}
			next, outcome := s.StopForCancel(d.now())
			if outcome != shipment.StopStopped {
				writeStale(w, r)
				return
			}
			bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if err := d.Stock.ReleaseCommitted(r.Context(), bearer, s.OrderID, s.WarehouseID); err != nil {
				writeStopStockError(w, r, err)
				return
			}
			opts := shipment.SaveOptions{Events: []events.DomainEvent{stoppedEvent(d, next)}}
			if next.PaymentMethod == "COD" {
				opts.Events = append(opts.Events, codCancelledEvent(next, d, "PICK_BLOCKED"))
			}
			if err := d.Shipments.SaveWith(r.Context(), next, s.Version, opts); err != nil {
				writeStoreError(w, r, err)
				return
			}
			d.record(r, next, timeline.TypeStopped, "")
			s = next
		}
		for _, it := range s.Items {
			caseID := shipment.NewCase(s, shipment.CasePickShortage, it.SkuID, 0, "", d.now()).CaseID
			if err := d.Shipments.CloseCase(r.Context(), caseID); err != nil {
				writeStoreError(w, r, err)
				return
			}
		}
		response.JSON(w, http.StatusOK, "Blocked parcel stopped", viewOf(s), nil)
	}
}
