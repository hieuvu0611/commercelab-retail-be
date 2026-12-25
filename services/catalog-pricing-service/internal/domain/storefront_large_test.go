package domain_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/services/catalog-pricing-service/internal/domain"
)

type largeCatalogue struct {
	domain.StorefrontStore
	size, largestBatch int
}

func (l *largeCatalogue) FindPublished(context.Context, string, []string) ([]domain.PublishedRef, error) {
	refs := make([]domain.PublishedRef, l.size)
	for i := range refs {
		refs[i] = domain.PublishedRef{ID: fmt.Sprintf("P-%05d", i), PublishedAt: time.Unix(int64(i), 0)}
	}
	return refs, nil
}

func (l *largeCatalogue) ActiveSKURefs(_ context.Context, ids []string, _ map[string][]string) ([]domain.SKURef, error) {
	l.largestBatch = max(l.largestBatch, len(ids))
	refs := make([]domain.SKURef, len(ids))
	for i, id := range ids {
		refs[i] = domain.SKURef{SkuID: "SKU-" + id, ProductID: id}
	}
	return refs, nil
}

func (l *largeCatalogue) ActiveSKUs(_ context.Context, ids []string, _ map[string][]string) ([]domain.SKU, error) {
	skus := make([]domain.SKU, len(ids))
	for i, id := range ids {
		skus[i] = domain.SKU{SkuID: "SKU-" + id, ProductID: id, IsActive: true}
	}
	return skus, nil
}

func (l *largeCatalogue) PublishedByIDs(_ context.Context, ids []string) ([]domain.Product, error) {
	products := make([]domain.Product, len(ids))
	for i, id := range ids {
		products[i] = domain.Product{ID: id, Name: id}
	}
	return products, nil
}

type pricedByNumber struct{}

func (pricedByNumber) OrderablePrices(_ context.Context, ids []string) (map[string]domain.SKUPrice, error) {
	prices := make(map[string]domain.SKUPrice, len(ids))
	for _, id := range ids {
		var n int64
		if _, err := fmt.Sscanf(id, "SKU-P-%d", &n); err != nil {
			return nil, err
		}
		prices[id] = domain.SKUPrice{UnitPriceVND: n + 1}
	}
	return prices, nil
}

func (p pricedByNumber) PriceRanges(ctx context.Context, refs []domain.SKURef, minVND, maxVND *int64) (map[string]domain.PriceRange, error) {
	ids := make([]string, len(refs))
	for i, ref := range refs {
		ids[i] = ref.SkuID
	}
	prices, err := p.OrderablePrices(ctx, ids)
	return domain.PriceRangesFrom(refs, prices, minVND, maxVND), err
}

func TestEveryProductOfALargeCatalogueIsListedSortedAndCounted(t *testing.T) {
	store := &largeCatalogue{size: 12_345}
	service := domain.NewStorefrontService(store, nil, pricedByNumber{})

	page, err := service.List(context.Background(), domain.StorefrontQuery{Sort: domain.SortPriceDesc, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 12_345 || page.Items[0].ID != "P-12344" || page.PageCount != 1235 {
		t.Fatalf("total %d, first %s, pages %d", page.Total, page.Items[0].ID, page.PageCount)
	}
	if store.largestBatch > 1000 {
		t.Fatalf("one query asked for %d products", store.largestBatch)
	}
}
