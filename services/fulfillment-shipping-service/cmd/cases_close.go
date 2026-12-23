package main

import (
	"errors"
	"net/http"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/fulfillment-shipping-service/internal/shipment"
)

func registerInternalCaseRoutes(mux *http.ServeMux, store shipment.Store) {
	mux.Handle("GET /api/v1/internal/cases/{caseId}", internalauth.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		found, err := store.GetCase(r.Context(), r.PathValue("caseId"))
		if errors.Is(err, shipment.ErrNotFound) {
			response.Error(w, r, http.StatusNotFound, "CASE_NOT_FOUND", "Case not found", nil)
			return
		}
		if err != nil {
			writeStoreError(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "Case", found, nil)
	})))
	mux.Handle("POST /api/v1/internal/cases/{caseId}/close", internalauth.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := store.CloseCase(r.Context(), r.PathValue("caseId")); err != nil {
			writeStoreError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})))
}
