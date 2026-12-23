package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/services/catalog-pricing-service/internal/cart"
	"github.com/hieuvu0611/commercelab-retail-be/services/catalog-pricing-service/internal/domain"
	"github.com/hieuvu0611/commercelab-retail-be/services/catalog-pricing-service/internal/repository"
)

func newDetailsEnv(t *testing.T) (*productEnv, domain.ProductView, cart.Store) {
	t.Helper()
	authtest.Configure(t)
	catStore := domain.NewMemoryCategoryStore()
	cats := domain.NewCategoryService(catStore)
	repo := repository.NewCatalogPricingRepository(nil, nil)
	prods := domain.NewProductService(domain.NewMemoryProductStore(), cats).WithPricing(repo, repo)
	carts := cart.NewMemoryStore()
	srv := NewServerWithDeps(repo, false, false, Deps{Categories: cats, Products: prods, Carts: carts})
	env := &productEnv{categoryEnv: &categoryEnv{srv: srv, store: catStore}}
	env.category = env.create(t, "", "City", "city")
	p := env.createProduct(t, "city-backpack")
	for i, body := range []string{
		`{"skuId":"SKU-BLACK","attributes":{"color":"Black","capacity":"20 L"},"version":1}`,
		`{"skuId":"SKU-RED","attributes":{"color":"Red","capacity":"20 L"},"version":2}`,
	} {
		rec := env.do(http.MethodPost, "/api/v1/admin/products/"+p.ID+"/skus", token(t, "PRODUCT_STAFF"), body)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create sku %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	return env, p, carts
}

func TestAdminListCountsSKUs(t *testing.T) {
	env, _, _ := newDetailsEnv(t)
	env.createProduct(t, "empty-bag")

	rec := env.do(http.MethodGet, "/api/v1/admin/products?limit=10", token(t, "PRODUCT_STAFF"), "")

	var resp struct {
		Data []struct {
			Slug     string `json:"slug"`
			SKUCount *int   `json:"skuCount"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Data) != 2 {
		t.Fatalf("list: %d %s %v", rec.Code, rec.Body, err)
	}
	want := map[string]int{"city-backpack": 2, "empty-bag": 0}
	for _, p := range resp.Data {
		if p.SKUCount == nil || *p.SKUCount != want[p.Slug] {
			t.Fatalf("%s: skuCount = %v, want %d (%s)", p.Slug, p.SKUCount, want[p.Slug], rec.Body)
		}
	}
}

func TestAdminProductShowsThePriceInForceOfEachSKU(t *testing.T) {
	env, p, _ := newDetailsEnv(t)
	for _, body := range []string{`{"unitPriceVnd":300000}`, `{"unitPriceVnd":350000,"effectiveFrom":"2099-01-01T00:00:00Z"}`} {
		rec := env.do(http.MethodPut, "/api/v1/admin/skus/SKU-BLACK/price", token(t, "MARKETING"), body)
		if rec.Code != http.StatusOK {
			t.Fatalf("set price: %d %s", rec.Code, rec.Body)
		}
	}

	rec := env.do(http.MethodGet, "/api/v1/admin/products/"+p.ID, token(t, "PRODUCT_STAFF"), "")

	var resp struct {
		Data struct {
			SKUs []struct {
				SkuID        string           `json:"skuId"`
				UnitPriceVND *json.RawMessage `json:"unitPriceVnd"`
			} `json:"skus"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Data.SKUs) != 2 {
		t.Fatalf("detail: %d %s %v", rec.Code, rec.Body, err)
	}
	for _, sku := range resp.Data.SKUs {
		got := "null"
		if sku.UnitPriceVND != nil {
			got = string(*sku.UnitPriceVND)
		}
		if want := map[string]string{"SKU-BLACK": "300000", "SKU-RED": "null"}[sku.SkuID]; got != want {
			t.Fatalf("%s: price %s, want %s (%s)", sku.SkuID, got, want, rec.Body)
		}
	}
}

func TestCartLinesDescribeTheirProduct(t *testing.T) {
	env, p, carts := newDetailsEnv(t)
	if err := carts.SetMany(context.Background(), "user-lan", map[string]int64{"SKU-BLACK": 1, "SKU-GONE": 2}); err != nil {
		t.Fatal(err)
	}

	rec := cartDo(env.srv, http.MethodGet, "/api/v1/carts/me", userToken(t, "user-lan"), "")

	var resp cartResp
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Data.Items) != 2 {
		t.Fatalf("cart: %d %s %v", rec.Code, rec.Body, err)
	}
	known, unknown := resp.Data.Items[0], resp.Data.Items[1]
	if known.ProductID != p.ID || known.Slug != "city-backpack" || known.Attributes["color"] != "Black" {
		t.Fatalf("line = %+v", known)
	}
	if unknown.ProductID != "" || unknown.Slug != "" || unknown.Attributes != nil {
		t.Fatalf("unknown line = %+v", unknown)
	}
}

func userToken(t *testing.T, userID string) string {
	t.Helper()
	tok, err := auth.SignAccessToken(auth.Identity{UserID: userID, Roles: []string{"CUSTOMER"}})
	if err != nil {
		t.Fatal(err)
	}
	return tok
}
