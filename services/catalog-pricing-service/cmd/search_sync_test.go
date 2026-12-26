package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/services/catalog-pricing-service/internal/domain"
	"github.com/hieuvu0611/commercelab-retail-be/services/catalog-pricing-service/internal/search"
)

type publishedStub struct {
	domain.StorefrontStore
	ids []string
}

func (s publishedStub) FindPublished(context.Context, string, []string) ([]domain.PublishedRef, error) {
	refs := make([]domain.PublishedRef, len(s.ids))
	for i, id := range s.ids {
		refs[i] = domain.PublishedRef{ID: id}
	}
	return refs, nil
}

func (s publishedStub) PublishedByIDs(_ context.Context, ids []string) ([]domain.Product, error) {
	products := make([]domain.Product, len(ids))
	for i, id := range ids {
		products[i] = domain.Product{ID: id, Name: id}
	}
	return products, nil
}

func (s publishedStub) ActiveSKUs(context.Context, []string, map[string][]string) ([]domain.SKU, error) {
	return nil, nil
}

type noPrices struct{ domain.PriceLookup }

func (noPrices) OrderablePrices(context.Context, []string) (map[string]domain.SKUPrice, error) {
	return nil, nil
}

func TestRebuildIndexesPublishedProductsAndPrunesTheRest(t *testing.T) {
	requests := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests[r.Method+" "+r.URL.Path] = string(body)
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusNotFound)
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	count, err := rebuildSearchIndex(context.Background(), publishedStub{ids: []string{"p1", "p2"}}, noPrices{},
		search.NewClient(server.URL, nil))

	if err != nil || count != 2 {
		t.Fatalf("count=%d err=%v", count, err)
	}
	index := search.DefaultIndex
	if _, ok := requests["PUT /"+index]; !ok {
		t.Errorf("the missing index was not created: %v", requests)
	}
	if !strings.Contains(requests["POST /_bulk"], `"p2"`) {
		t.Errorf("products were not indexed: %q", requests["POST /_bulk"])
	}
	pruned := requests["POST /"+index+"/_delete_by_query"]
	if !strings.Contains(pruned, `"must_not"`) || !strings.Contains(pruned, `["p1","p2"]`) {
		t.Errorf("unpublished products stay searchable: %q", pruned)
	}
}

func TestIndexSyncRebuildsAtStartAndAfterASuccessfulAdminChange(t *testing.T) {
	var mu sync.Mutex
	rebuilds := make(chan struct{}, 10)
	indexSync := newIndexSync()
	indexSync.bind(func(context.Context) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		rebuilds <- struct{}{}
		return 0, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go indexSync.run(ctx, time.Hour)
	expect := func(want bool, what string) {
		t.Helper()
		select {
		case <-rebuilds:
			if !want {
				t.Fatalf("%s rebuilt the index", what)
			}
		case <-time.After(200 * time.Millisecond):
			if want {
				t.Fatalf("%s did not rebuild the index", what)
			}
		}
	}
	expect(true, "starting")

	serve := func(method, path string, status int) {
		handler := indexSync.watch(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, path, nil))
	}
	serve(http.MethodGet, "/api/v1/admin/products", http.StatusOK)
	expect(false, "a read")
	serve(http.MethodPost, "/api/v1/admin/products/p1/publish", http.StatusConflict)
	expect(false, "a refused change")
	serve(http.MethodPost, "/api/v1/cart/items", http.StatusOK)
	expect(false, "a shopper request")
	serve(http.MethodPost, "/api/v1/admin/search/reindex", http.StatusOK)
	expect(false, "a manual reindex")
	serve(http.MethodPost, "/api/v1/admin/products/p1/publish", http.StatusOK)
	expect(true, "publishing")
}
