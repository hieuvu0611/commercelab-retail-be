package repository

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/services/catalog-pricing-service/internal/domain"
)

type storefrontBackend interface {
	domain.StorefrontStore
	InsertProduct(context.Context, domain.Product) error
	InsertSKU(context.Context, domain.SKU) error
}

type expectedSKU struct {
	id, color, size string
	active, open    bool
	price           *int64
}

type expectedProduct struct {
	id, category string
	published    bool
	publishedAt  *time.Time
	skus         []expectedSKU
}

func seedCharacterisationCatalogue(t *testing.T, ctx context.Context, store storefrontBackend, prices *CatalogPricingRepository, categoryIDs []string, prefix string) []expectedProduct {
	t.Helper()
	random := rand.New(rand.NewPCG(7, 11))
	base := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Millisecond)
	now := time.Now().UTC()
	amounts := []int64{100000, 150000, 150000, 200000, 300000, 450000}
	colors := []string{"Black", "Red", "Navy"}
	sizes := []string{"20 L", "30 L"}
	var out []expectedProduct
	for i := range 90 {
		letter := []string{"a", "B", "c", "D"}[i%4]
		product := expectedProduct{id: fmt.Sprintf("%s-%s%03d", prefix, letter, i), category: categoryIDs[random.IntN(len(categoryIDs))], published: random.IntN(10) > 0}
		if random.IntN(8) > 0 {
			at := base.Add(time.Duration(random.IntN(20)) * time.Minute)
			product.publishedAt = &at
		}
		status := domain.ProductPublished
		if !product.published {
			status = domain.ProductDraft
		}
		if err := store.InsertProduct(ctx, domain.Product{
			ID: product.id, Slug: strings.ToLower(product.id), Name: product.id, Brand: "Acme", PrimaryCategoryID: product.category,
			CategoryIDs: []string{product.category}, VariantAxes: []string{"color", "capacity"}, Specs: map[string]any{},
			Images: []domain.ProductImage{}, Status: status, Version: 1, CreatedAt: base, UpdatedAt: base, PublishedAt: product.publishedAt,
		}); err != nil {
			t.Fatal(err)
		}
		for n := range random.IntN(4) {
			sku := expectedSKU{
				id: fmt.Sprintf("SKU-%s-%d", strings.ToUpper(product.id), n), color: colors[(i+n)%len(colors)], size: sizes[random.IntN(len(sizes))],
				active: random.IntN(8) > 0, open: random.IntN(8) > 0,
			}
			if err := store.InsertSKU(ctx, domain.SKU{SkuID: sku.id, ProductID: product.id, Attributes: map[string]string{"color": sku.color, "capacity": sku.size}, IsActive: sku.active}); err != nil {
				t.Fatal(err)
			}
			setPrice := func(amount int64, from time.Time) {
				if err := prices.SetSkuPrice(ctx, domain.SetPriceInput{SkuID: sku.id, ProductID: product.id, SkuName: sku.id, UnitPriceVND: amount, EffectiveFrom: from, ChangedBy: "test", Orderable: true}); err != nil {
					t.Fatal(err)
				}
			}
			amount := amounts[random.IntN(len(amounts))]
			switch random.IntN(8) {
			case 0:
			case 1:
				setPrice(amount, now.Add(24*time.Hour))
			case 2:
				setPrice(amount+7000, now.Add(-2*time.Hour))
				setPrice(amount, now.Add(-time.Hour))
				sku.price = &amount
			case 3:
				setPrice(amount, now.Add(-time.Hour))
				setPrice(amount+7000, now.Add(24*time.Hour))
				sku.price = &amount
			default:
				setPrice(amount, now.Add(-time.Hour))
				sku.price = &amount
			}
			product.skus = append(product.skus, sku)
		}
		open := []string{}
		for _, sku := range product.skus {
			if sku.open {
				open = append(open, sku.id)
			}
		}
		if err := prices.SetOrderable(ctx, product.id, open); err != nil {
			t.Fatal(err)
		}
		out = append(out, product)
	}
	return out
}

type expectedItem struct {
	id       string
	at       time.Time
	min, max int64
	options  map[string][]string
}

func expectedListing(products []expectedProduct, q domain.StorefrontQuery, categories []string) []expectedItem {
	accepts := func(axis, value string) bool {
		wanted, filtered := q.Attrs[axis]
		return !filtered || slices.ContainsFunc(wanted, func(w string) bool { return strings.EqualFold(w, value) })
	}
	var items []expectedItem
	for _, p := range products {
		if !p.published || (categories != nil && !slices.Contains(categories, p.category)) {
			continue
		}
		item := expectedItem{id: p.id, options: map[string][]string{}}
		if p.publishedAt != nil {
			item.at = *p.publishedAt
		}
		matched := false
		for _, k := range p.skus {
			if !k.active || !k.open || k.price == nil || !accepts("color", k.color) || !accepts("capacity", k.size) ||
				(q.MinPrice != nil && *k.price < *q.MinPrice) || (q.MaxPrice != nil && *k.price > *q.MaxPrice) {
				continue
			}
			if !matched {
				item.min, item.max, matched = *k.price, *k.price, true
			}
			item.min, item.max = min(item.min, *k.price), max(item.max, *k.price)
			for axis, value := range map[string]string{"color": k.color, "capacity": k.size} {
				if !slices.Contains(item.options[axis], value) {
					item.options[axis] = append(item.options[axis], value)
					slices.Sort(item.options[axis])
				}
			}
		}
		if matched {
			items = append(items, item)
		}
	}
	slices.SortFunc(items, func(a, b expectedItem) int {
		switch {
		case q.Sort == domain.SortPriceAsc && a.min != b.min:
			return int(a.min - b.min)
		case q.Sort == domain.SortPriceDesc && a.min != b.min:
			return int(b.min - a.min)
		case !a.at.Equal(b.at):
			return b.at.Compare(a.at)
		}
		return strings.Compare(a.id, b.id)
	})
	return items
}

func assertStorefrontListings(t *testing.T, ctx context.Context, store storefrontBackend, categoryService *domain.CategoryService, prices *CatalogPricingRepository, prefix string) {
	t.Helper()
	parent, err := categoryService.Create(ctx, domain.CreateCategoryInput{Name: "Packs", Slug: "packs"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := categoryService.Create(ctx, domain.CreateCategoryInput{ParentID: parent.ID, Name: "City", Slug: "city"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := categoryService.Create(ctx, domain.CreateCategoryInput{Name: "Bottles", Slug: "bottles"})
	if err != nil {
		t.Fatal(err)
	}
	products := seedCharacterisationCatalogue(t, ctx, store, prices, []string{parent.ID, child.ID, other.ID}, prefix)
	front := domain.NewStorefrontService(store, categoryService, prices)

	amount := func(v int64) *int64 { return &v }
	ranges := [][2]*int64{{nil, nil}, {amount(150000), nil}, {nil, amount(150000)}, {amount(150000), amount(300000)}, {amount(999999), nil}}
	attributes := []map[string][]string{nil, {"color": {"bLaCk"}}, {"color": {"red", "NAVY"}, "capacity": {"20 l"}}, {"color": {"none"}}}
	categories := map[string][]string{"": nil, "packs": {parent.ID, child.ID}, "packs/city": {child.ID}}
	compared := 0
	for path, ids := range categories {
		for _, attrs := range attributes {
			for _, bounds := range ranges {
				for _, sortBy := range []string{domain.SortNewest, domain.SortPriceAsc, domain.SortPriceDesc} {
					q := domain.StorefrontQuery{CategoryPath: path, Attrs: attrs, MinPrice: bounds[0], MaxPrice: bounds[1], Sort: sortBy, Limit: 7}
					want := expectedListing(products, q, ids)
					pages := (len(want) + q.Limit - 1) / q.Limit
					for number := 1; number <= pages+1; number++ {
						q.Page = number
						got, err := front.List(ctx, q)
						if err != nil {
							t.Fatal(err)
						}
						start := min((number-1)*q.Limit, len(want))
						window := want[start:min(start+q.Limit, len(want))]
						if got.Total != int64(len(want)) || got.PageCount != pages || len(got.Items) != len(window) {
							t.Fatalf("%q %v %v page %d: total %d pages %d items %d, want %d %d %d", path, attrs, sortBy, number, got.Total, got.PageCount, len(got.Items), len(want), pages, len(window))
						}
						for i, item := range got.Items {
							w := window[i]
							if item.ID != w.id || item.MinPriceVND != w.min || item.MaxPriceVND != w.max || fmt.Sprint(item.Options) != fmt.Sprint(w.options) || item.Availability != domain.AvailabilityUnknown {
								t.Fatalf("%q %v %v page %d item %d = %+v, want %+v", path, attrs, sortBy, number, i, item, w)
							}
							compared++
						}
					}
				}
			}
		}
	}
	if compared < 500 {
		t.Fatalf("only %d items compared", compared)
	}
}

func TestStorefrontListingsMatchTheCatalogue(t *testing.T) {
	store := domain.NewMemoryProductStore()
	assertStorefrontListings(t, context.Background(), store, domain.NewCategoryService(domain.NewMemoryCategoryStore()), NewCatalogPricingRepository(nil, nil), "mem")
}
