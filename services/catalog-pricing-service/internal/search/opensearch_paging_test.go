package search

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSearchReturnsEveryMatchPageByPage(t *testing.T) {
	const matches = 2500
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var body struct {
			Size        int      `json:"size"`
			SearchAfter []string `json:"search_after"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		start := 0
		if len(body.SearchAfter) == 1 {
			if _, err := fmt.Sscanf(body.SearchAfter[0], "P-%d", &start); err != nil {
				t.Error(err)
			}
			start++
		}
		hits := []map[string]any{}
		for i := start; i < min(start+body.Size, matches); i++ {
			id := fmt.Sprintf("P-%05d", i)
			hits = append(hits, map[string]any{"_id": id, "sort": []string{id}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"hits": map[string]any{"hits": hits}})
	}))
	defer srv.Close()

	result, err := NewClient(srv.URL, srv.Client()).Search(context.Background(), Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.ProductIDs) != matches || requests != 3 {
		t.Fatalf("%d products in %d requests", len(result.ProductIDs), requests)
	}
}
