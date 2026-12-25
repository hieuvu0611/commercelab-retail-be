package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/internal/domain"
	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/internal/repository"
)

func registerCaseRoutes(
	mux *http.ServeMux,
	caseRepo *repository.CaseRepository,
	ledgerRepo *repository.LedgerRepository,
	settleRepo *repository.SettlementRepository,
) {
	financeAuth := func(h http.HandlerFunc) http.Handler {
		return auth.RequireAuth(auth.RequireRole("FINANCE", "FINANCE_MGR", "OPS_MGR", "ADMIN")(h))
	}

	approverAuth := func(h http.HandlerFunc) http.Handler {
		return auth.RequireAuth(auth.RequireRole("FINANCE_MGR", "OPS_MGR", "ADMIN")(h))
	}

	// GET /api/v1/admin/ledger/discrepancies - List discrepancy cases
	mux.Handle("GET /api/v1/admin/ledger/discrepancies", financeAuth(func(w http.ResponseWriter, r *http.Request) {
		status := r.URL.Query().Get("status")
		batchID := r.URL.Query().Get("batchId")
		orderID := r.URL.Query().Get("orderId")

		cases, err := caseRepo.ListCases(r.Context(), repository.CaseFilter{
			Status:  status,
			BatchID: batchID,
			OrderID: orderID,
		})
		if err != nil {
			dependency.WriteFailure(w, r, err, "Failed to list discrepancy cases")
			return
		}
		response.JSON(w, http.StatusOK, "Discrepancy cases retrieved", cases, nil)
	}))

	// GET /api/v1/admin/ledger/discrepancies/{id} - Get single case
	mux.Handle("GET /api/v1/admin/ledger/discrepancies/{id}", financeAuth(func(w http.ResponseWriter, r *http.Request) {
		caseID := r.PathValue("id")
		c, err := caseRepo.GetCase(r.Context(), caseID)
		if err != nil {
			if errors.Is(err, repository.ErrCaseNotFound) {
				response.Error(w, r, http.StatusNotFound, "NOT_FOUND", "Discrepancy case not found", nil)
				return
			}
			dependency.WriteFailure(w, r, err, "Failed to get discrepancy case")
			return
		}
		response.JSON(w, http.StatusOK, "Discrepancy case retrieved", c, nil)
	}))

	mux.Handle("POST /api/v1/admin/ledger/discrepancies/{id}/propose", financeAuth(func(w http.ResponseWriter, r *http.Request) {
		actor, ok := caseActor(w, r)
		if !ok {
			return
		}
		var req domain.ProposeResolutionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			response.Error(w, r, http.StatusBadRequest, "INVALID_PAYLOAD", "Invalid JSON payload", nil)
			return
		}
		proposed, err := caseRepo.ProposeCase(r.Context(), r.PathValue("id"), req, actor)
		if err != nil {
			writeCaseError(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "Resolution submitted for approval", proposed, nil)
	}))

	mux.Handle("POST /api/v1/admin/ledger/discrepancies/{id}/approve", approverAuth(func(w http.ResponseWriter, r *http.Request) {
		actor, ok := caseActor(w, r)
		if !ok {
			return
		}
		approved, entry, err := caseRepo.ApproveCase(r.Context(), r.PathValue("id"), actor, ledgerRepo, settleRepo)
		if err != nil {
			writeCaseError(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "Discrepancy case resolved", map[string]any{
			"case":         approved,
			"journalEntry": entry,
		}, nil)
	}))

	mux.Handle("POST /api/v1/admin/ledger/discrepancies/{id}/reject", approverAuth(func(w http.ResponseWriter, r *http.Request) {
		actor, ok := caseActor(w, r)
		if !ok {
			return
		}
		var req struct {
			Notes string `json:"notes"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			response.Error(w, r, http.StatusBadRequest, "INVALID_PAYLOAD", "Invalid JSON payload", nil)
			return
		}
		rejected, err := caseRepo.RejectCase(r.Context(), r.PathValue("id"), req.Notes, actor)
		if err != nil {
			writeCaseError(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "Resolution rejected", rejected, nil)
	}))
}

func registerInternalCaseRoutes(mux *http.ServeMux, caseRepo *repository.CaseRepository) {
	internal := func(h http.HandlerFunc) http.Handler { return internalauth.Require(h) }

	mux.Handle("GET /api/v1/internal/ledger/discrepancies", internal(func(w http.ResponseWriter, r *http.Request) {
		cases, err := caseRepo.ListCases(r.Context(), repository.CaseFilter{})
		if err != nil {
			dependency.WriteFailure(w, r, err, "Failed to list discrepancy cases")
			return
		}
		open := slices.DeleteFunc(cases, func(c domain.ReconciliationCase) bool { return c.Status == domain.CaseStatusResolved })
		response.JSON(w, http.StatusOK, "Open discrepancy cases retrieved", open, nil)
	}))

	mux.Handle("GET /api/v1/internal/ledger/discrepancies/{id}", internal(func(w http.ResponseWriter, r *http.Request) {
		c, err := caseRepo.GetCase(r.Context(), r.PathValue("id"))
		if err != nil {
			writeCaseError(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "Discrepancy case retrieved", c, nil)
	}))

	mux.Handle("PUT /api/v1/internal/ledger/discrepancies/{id}/assignment", internal(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			OwnerID string    `json:"ownerId"`
			DueAt   time.Time `json:"dueAt"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			response.Error(w, r, http.StatusBadRequest, "INVALID_PAYLOAD", "Invalid JSON payload", nil)
			return
		}
		assigned, err := caseRepo.AssignCase(r.Context(), r.PathValue("id"), req.OwnerID, req.DueAt)
		if err != nil {
			writeCaseError(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "Discrepancy case assigned", assigned, nil)
	}))
}

func caseActor(w http.ResponseWriter, r *http.Request) (string, bool) {
	if claims, ok := auth.ClaimsFrom(r.Context()); ok {
		if claims.UserID != "" {
			return claims.UserID, true
		}
		if claims.Subject != "" {
			return claims.Subject, true
		}
	}
	response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "The signed-in user could not be identified", nil)
	return "", false
}

func writeCaseError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, repository.ErrCaseNotFound):
		response.Error(w, r, http.StatusNotFound, "NOT_FOUND", "Discrepancy case not found", nil)
	case errors.Is(err, domain.ErrSelfApproval):
		response.Error(w, r, http.StatusForbidden, "SELF_APPROVAL", err.Error(), nil)
	case errors.Is(err, domain.ErrCaseState):
		response.Error(w, r, http.StatusConflict, "INVALID_CASE_STATE", err.Error(), nil)
	case errors.Is(err, domain.ErrInvalidResolution), errors.Is(err, domain.ErrInvalidAssignment):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_FAILED", err.Error(), nil)
	default:
		dependency.WriteFailure(w, r, err, "Failed to update the discrepancy case")
	}
}
