package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/repository"
)

func TestAdjustmentFeedIsInternalAndListsWhatNeedsApproval(t *testing.T) {
	authtest.Configure(t)
	t.Cleanup(internalauth.Reset)
	repo := repository.NewInventoryRepository(nil)
	srv := newTestServer(repo, false)
	staff := auth.Identity{UserID: "wh-staff-01", Roles: []string{"WAREHOUSE_STAFF"}, WarehouseScopes: []string{"WH-HCM-01"}}

	started := time.Now().Add(-time.Minute)
	created := call(t, srv, http.MethodPost, "/api/v1/admin/inventory/stocktakes", `{"warehouseId":"WH-HCM-01"}`, &staff)
	var stocktake struct {
		Data struct {
			StocktakeID string `json:"stocktakeId"`
		} `json:"data"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &stocktake); err != nil {
		t.Fatal(err)
	}
	counted := call(t, srv, http.MethodPost, "/api/v1/admin/inventory/stocktakes/"+stocktake.Data.StocktakeID+"/count",
		`{"lines":[{"skuId":"SKU-BALO-BLACK-20L","countedOnHand":85,"unitCostVnd":200000}]}`, &staff)
	if counted.Code != http.StatusOK {
		t.Fatalf("count = %d %s", counted.Code, counted.Body.String())
	}

	const path = "/api/v1/inventory/internal/adjustments"
	anonymous := httptest.NewRecorder()
	NewServer(repo, false).ServeHTTP(anonymous, httptest.NewRequest(http.MethodGet, path, nil))
	if anonymous.Code != http.StatusUnauthorized && anonymous.Code != http.StatusForbidden {
		t.Fatalf("without the internal token = %d", anonymous.Code)
	}

	listed := call(t, srv, http.MethodGet, path, "", nil)
	var feed struct {
		Data []struct {
			AdjustmentID          string    `json:"adjustmentId"`
			Status                string    `json:"status"`
			MakerID               string    `json:"makerId"`
			RequiresJointApproval bool      `json:"requiresJointApproval"`
			ChangedAt             time.Time `json:"changedAt"`
		} `json:"data"`
	}
	if err := json.Unmarshal(listed.Body.Bytes(), &feed); err != nil || listed.Code != http.StatusOK {
		t.Fatalf("feed = %d %s %v", listed.Code, listed.Body.String(), err)
	}
	if len(feed.Data) != 1 {
		t.Fatalf("feed = %+v", feed.Data)
	}
	got := feed.Data[0]
	if got.AdjustmentID == "" || got.Status != "PENDING_APPROVAL" || got.MakerID != "wh-staff-01" || !got.RequiresJointApproval || got.ChangedAt.Before(started) {
		t.Fatalf("feed entry = %+v", got)
	}
}
