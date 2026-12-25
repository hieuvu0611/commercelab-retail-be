//go:build integration

package repository

import (
	"context"
	"fmt"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/db"
	"github.com/hieuvu0611/commercelab-retail-be/services/catalog-pricing-service/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func realStorefrontBackend(tb testing.TB) (context.Context, *db.MongoStore, *MongoProductStore, *CatalogPricingRepository, *pgxpool.Pool) {
	tb.Helper()
	uri, dsn := os.Getenv("MONGO_URI"), os.Getenv("DATABASE_URL_PRICING")
	if uri == "" || dsn == "" {
		tb.Skip("MONGO_URI and DATABASE_URL_PRICING are not set; run `make test-integration`")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	tb.Cleanup(cancel)
	mongoStore, err := db.NewMongoStore(uri, fmt.Sprintf("it_storefront_%d", time.Now().UnixNano()))
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		_ = mongoStore.Database().Drop(context.Background())
		_ = mongoStore.Close(context.Background())
	})
	store, err := NewMongoProductStore(ctx, mongoStore)
	if err != nil {
		tb.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(pool.Close)
	return ctx, mongoStore, store, NewCatalogPricingRepository(pool, mongoStore), pool
}

func TestStorefrontListingsMatchTheCatalogueOnRealStores(t *testing.T) {
	ctx, mongoStore, store, prices, _ := realStorefrontBackend(t)
	categories, err := NewMongoCategoryStore(ctx, mongoStore)
	if err != nil {
		t.Fatal(err)
	}
	assertStorefrontListings(t, ctx, store, domain.NewCategoryService(categories), prices, fmt.Sprintf("it%d", time.Now().UnixNano()))
}

func seedBenchmarkCatalogue(b *testing.B, ctx context.Context, mongoStore *db.MongoStore, pool *pgxpool.Pool, size int) {
	b.Helper()
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	prefix := fmt.Sprintf("b%d", time.Now().UnixNano())
	var products, skus []any
	var priceRows, historyRows [][]any
	for i := range size {
		id := fmt.Sprintf("%s-%06d", prefix, i)
		published := at.Add(time.Duration(i) * time.Millisecond)
		products = append(products, domain.Product{
			ID: id, Slug: id, Name: "Backpack " + id, Description: "A durable backpack for daily use in the city and on trips", Brand: "Acme",
			PrimaryCategoryID: "CAT", CategoryIDs: []string{"CAT"}, VariantAxes: []string{"color"}, Specs: map[string]any{},
			Images: []domain.ProductImage{{ID: "i", Key: "k"}}, Status: domain.ProductPublished, Version: 1, CreatedAt: published, UpdatedAt: published, PublishedAt: &published,
		})
		for n, color := range []string{"Black", "Red", "Navy", "Green"} {
			sku := fmt.Sprintf("SKU-%s-%d", id, n)
			amount := int64(100000 + (i*7919+n*1000)%900000)
			skus = append(skus, domain.SKU{SkuID: sku, ProductID: id, Attributes: map[string]string{"color": color}, IsActive: true, CreatedAt: at, UpdatedAt: at})
			priceRows = append(priceRows, []any{sku, id, sku, amount, true, at})
			historyRows = append(historyRows, []any{sku, amount, at, "bench"})
		}
	}
	for collection, documents := range map[string][]any{productCollection: products, skuCollection: skus} {
		if _, err := mongoStore.Database().Collection(collection).InsertMany(ctx, documents); err != nil {
			b.Fatal(err)
		}
	}
	if _, err := pool.CopyFrom(ctx, pgx.Identifier{"sku_prices"}, []string{"sku_id", "product_id", "sku_name", "unit_price_vnd", "is_published", "effective_from"}, pgx.CopyFromRows(priceRows)); err != nil {
		b.Fatal(err)
	}
	if _, err := pool.CopyFrom(ctx, pgx.Identifier{"sku_price_history"}, []string{"sku_id", "unit_price_vnd", "effective_from", "changed_by"}, pgx.CopyFromRows(historyRows)); err != nil {
		b.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "ANALYZE sku_prices, sku_price_history"); err != nil {
		b.Fatal(err)
	}
}

func processCPU() time.Duration {
	var usage syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}

func BenchmarkStorefrontList(b *testing.B) {
	amount := func(v int64) *int64 { return &v }
	queries := []struct {
		name  string
		query domain.StorefrontQuery
	}{
		{"newest", domain.StorefrontQuery{Limit: 10}},
		{"price_range_sorted", domain.StorefrontQuery{Sort: domain.SortPriceAsc, MinPrice: amount(200000), MaxPrice: amount(600000), Limit: 10, Page: 2}},
		{"attribute", domain.StorefrontQuery{Attrs: map[string][]string{"color": {"black"}}}},
	}
	for _, size := range []int{30, 1000, 5000} {
		ctx, mongoStore, store, prices, pool := realStorefrontBackend(b)
		seedBenchmarkCatalogue(b, ctx, mongoStore, pool, size)
		front := domain.NewStorefrontService(store, nil, prices)
		for _, q := range queries {
			b.Run(fmt.Sprintf("%d/%s", size, q.name), func(b *testing.B) {
				b.ReportAllocs()
				start := processCPU()
				for b.Loop() {
					page, err := front.List(ctx, q.query)
					if err != nil || len(page.Items) == 0 {
						b.Fatal(page.Total, err)
					}
				}
				b.ReportMetric(float64((processCPU()-start).Microseconds())/1000/float64(b.N), "cpu-ms/op")
			})
		}
	}
}
