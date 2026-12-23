package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/internal/repository"
)

func TestLedgerListsArePaged(t *testing.T) {
	authtest.Configure(t)
	repo := repository.NewLedgerRepository(nil)
	srv := NewServer(repo, repository.NewSettlementRepository(nil), nil, nil, false)
	finance := auth.Identity{UserID: "fin-01", Roles: []string{"FINANCE"}, WarehouseScopes: []string{"ALL"}}
	for i := 1; i <= 3; i++ {
		recordCollection(t, repo, fmt.Sprintf("O-%d", i), 100000)
		body, _ := json.Marshal(map[string]string{"content": fmt.Sprintf("transaction_ref,order_id,type,gross_amount_vnd,fee_amount_vnd,net_amount_vnd,transacted_at\nTX-%d,O-%d,COLLECTION,100000,1000,99000,2026-11-16", i, i)})
		if rec := call(t, srv, http.MethodPost, "/api/v1/admin/ledger/settlements/import", string(body), &finance); rec.Code != http.StatusCreated {
			t.Fatalf("import = %d %s", rec.Code, rec.Body)
		}
	}

	for path, key := range map[string]string{"/api/v1/admin/ledger/entries": "entries", "/api/v1/admin/ledger/settlements/batches": "batches"} {
		for _, tc := range []struct {
			query string
			rows  int
			meta  response.Metadata
		}{
			{"?page=2&limit=2", 1, response.Metadata{Total: 3, Page: 2, PageCount: 2, Limit: 2}},
			{"", 3, response.Metadata{Total: 3, Page: 1, PageCount: 1, Limit: 50}},
			{"?offset=1&limit=1", 1, response.Metadata{Total: 3, Page: 2, PageCount: 3, Limit: 1}},
			{"?page=9&limit=2", 0, response.Metadata{Total: 3, Page: 9, PageCount: 2, Limit: 2}},
		} {
			rec := call(t, srv, http.MethodGet, path+tc.query, "", &finance)
			var resp struct {
				Data     map[string]json.RawMessage `json:"data"`
				Metadata response.Metadata          `json:"metadata"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("%s%s: %d %s", path, tc.query, rec.Code, rec.Body)
			}
			var rows []any
			if err := json.Unmarshal(resp.Data[key], &rows); err != nil {
				t.Fatalf("%s%s: %s", path, tc.query, rec.Body)
			}
			if len(rows) != tc.rows || resp.Metadata != tc.meta {
				t.Fatalf("%s%s: rows %d metadata %+v, want %d %+v", path, tc.query, len(rows), resp.Metadata, tc.rows, tc.meta)
			}
		}
	}
}
