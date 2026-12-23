package main

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/internal/repository"
)

func registerLedgerRoutes(mux *http.ServeMux, repo *repository.LedgerRepository) {
	financeAuth := func(h http.HandlerFunc) http.Handler {
		return auth.RequireAuth(auth.RequireRole("FINANCE", "FINANCE_MGR", "OPS_MGR", "ADMIN")(h))
	}

	// GET /api/v1/admin/ledger/accounts - List Chart of Accounts with balances
	mux.Handle("GET /api/v1/admin/ledger/accounts", financeAuth(func(w http.ResponseWriter, r *http.Request) {
		accounts, err := repo.ListAccounts(r.Context())
		if err != nil {
			response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Failed to list accounts", nil)
			return
		}
		response.JSON(w, http.StatusOK, "Accounts retrieved", accounts, nil)
	}))

	// GET /api/v1/admin/ledger/entries - List Journal Entries
	mux.Handle("GET /api/v1/admin/ledger/entries", financeAuth(func(w http.ResponseWriter, r *http.Request) {
		refID := r.URL.Query().Get("referenceId")
		limit := 50
		offset := 0
		if l := r.URL.Query().Get("limit"); l != "" {
			if parsed, err := strconv.Atoi(l); err == nil && parsed > 0 {
				limit = parsed
			}
		}
		if o := r.URL.Query().Get("offset"); o != "" {
			if parsed, err := strconv.Atoi(o); err == nil && parsed >= 0 {
				offset = parsed
			}
		}

		entries, total, err := repo.ListJournalEntries(r.Context(), refID, limit, offset)
		if err != nil {
			response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Failed to list journal entries", nil)
			return
		}
		response.JSON(w, http.StatusOK, "Journal entries retrieved", map[string]any{
			"entries": entries,
			"total":   total,
			"limit":   limit,
			"offset":  offset,
		}, nil)
	}))

	// GET /api/v1/admin/ledger/entries/{id} - Get single journal entry
	mux.Handle("GET /api/v1/admin/ledger/entries/{id}", financeAuth(func(w http.ResponseWriter, r *http.Request) {
		entryID := r.PathValue("id")
		entry, err := repo.GetJournalEntry(r.Context(), entryID)
		if err != nil {
			if errors.Is(err, repository.ErrEntryNotFound) {
				response.Error(w, r, http.StatusNotFound, "NOT_FOUND", "Journal entry not found", nil)
				return
			}
			response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Failed to get entry", nil)
			return
		}
		response.JSON(w, http.StatusOK, "Journal entry retrieved", entry, nil)
	}))
}
