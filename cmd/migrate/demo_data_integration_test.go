//go:build integration

package main

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/db"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/password"
)

type demoCount struct {
	dsnEnv string
	query  string
	seeded int
}

var demoCounts = []demoCount{
	{"DATABASE_URL_IAM", `SELECT COUNT(*) FROM iam.users`, 12},
	{"DATABASE_URL_IAM", `SELECT COUNT(*) FROM iam.user_roles`, 12},
	{"DATABASE_URL_PRICING", `SELECT COUNT(*) FROM pricing.sku_prices WHERE sku_id IN ('SKU-BALO-BLACK-20L', 'SKU-BOTTLE-BLUE-500ML')`, 2},
	{"DATABASE_URL_PRICING", `SELECT COUNT(*) FROM pricing.sku_price_history WHERE sku_id IN ('SKU-BALO-BLACK-20L', 'SKU-BOTTLE-BLUE-500ML')`, 2},
	{"DATABASE_URL_INVENTORY", `SELECT COUNT(*) FROM inventory.stock_items WHERE sku_id IN ('SKU-BALO-BLACK-20L', 'SKU-BOTTLE-BLUE-500ML')`, 4},
	{"DATABASE_URL_INVENTORY", `SELECT COUNT(*) FROM inventory.stock_movements WHERE type = 'OPENING' AND sku_id IN ('SKU-BALO-BLACK-20L', 'SKU-BOTTLE-BLUE-500ML')`, 4},
	{"DATABASE_URL_ORDERS", `SELECT COUNT(*) FROM orders.voucher_campaigns`, 2},
	{"DATABASE_URL_ORDERS", `SELECT COUNT(*) FROM orders.promotion_campaigns`, 2},
}

func demoConnection(t *testing.T, ctx context.Context, dsnEnv string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, os.Getenv(dsnEnv))
	if err != nil {
		t.Fatalf("connect with %s: %v", dsnEnv, err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func TestDemoData(t *testing.T) {
	state := os.Getenv("DEMO_DATA_STATE")
	if state != "empty" && state != "seeded" {
		t.Skip("DEMO_DATA_STATE is not set; scripts/test-integration.sh runs this right after migrating and after seeding")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	for _, count := range demoCounts {
		want := count.seeded
		if state == "empty" {
			want = 0
		}
		var got int
		if err := demoConnection(t, ctx, count.dsnEnv).QueryRow(ctx, count.query).Scan(&got); err != nil {
			t.Fatalf("%s: %v", count.query, err)
		}
		if got != want {
			t.Errorf("%s = %d, want %d", count.query, got, want)
		}
	}

	_, mongoStore, err := db.ConnectMongo(ctx, os.Getenv("MONGO_URI"), os.Getenv("MONGO_DATABASE"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mongoStore.Close(context.Background()) }()
	products, err := mongoStore.Database().Collection("catalog_products").CountDocuments(ctx, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if state == "empty" {
		if products != 0 {
			t.Errorf("catalog_products = %d, want 0", products)
		}
		return
	}
	if products != 30 {
		t.Errorf("catalog_products = %d, want 30", products)
	}
	assertDemoAccountsSignIn(t, ctx)
	assertScenarioValues(t, ctx)
}

func assertDemoAccountsSignIn(t *testing.T, ctx context.Context) {
	t.Helper()
	rows, err := demoConnection(t, ctx, "DATABASE_URL_IAM").Query(ctx, `SELECT email, password_hash, is_active FROM iam.users`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var email, hash string
		var active bool
		if err := rows.Scan(&email, &hash, &active); err != nil {
			t.Fatal(err)
		}
		if ok, err := password.Verify("Dev-Passw0rd-2026", hash); !active || !ok || err != nil {
			t.Errorf("%s cannot sign in: active=%v verified=%v err=%v", email, active, ok, err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func assertScenarioValues(t *testing.T, ctx context.Context) {
	t.Helper()
	pricing := demoConnection(t, ctx, "DATABASE_URL_PRICING")
	inventory := demoConnection(t, ctx, "DATABASE_URL_INVENTORY")
	for sku, want := range map[string]int64{"SKU-BALO-BLACK-20L": 300000, "SKU-BOTTLE-BLUE-500ML": 100000} {
		var price int64
		if err := pricing.QueryRow(ctx, `SELECT unit_price_vnd FROM pricing.sku_prices WHERE sku_id = $1`, sku).Scan(&price); err != nil || price != want {
			t.Errorf("price of %s = %d (%v), want %d", sku, price, err, want)
		}
	}
	for _, want := range []struct {
		sku, warehouse string
		onHand         int64
	}{
		{"SKU-BALO-BLACK-20L", "WH-HCM-01", 10},
		{"SKU-BOTTLE-BLUE-500ML", "WH-HCM-01", 20},
		{"SKU-BALO-BLACK-20L", "WH-HN-01", 5},
		{"SKU-BOTTLE-BLUE-500ML", "WH-HN-01", 10},
	} {
		var onHand, opening int64
		if err := inventory.QueryRow(ctx, `SELECT on_hand FROM inventory.stock_items WHERE sku_id = $1 AND warehouse_id = $2`, want.sku, want.warehouse).Scan(&onHand); err != nil || onHand != want.onHand {
			t.Errorf("stock of %s in %s = %d (%v), want %d", want.sku, want.warehouse, onHand, err, want.onHand)
		}
		if err := inventory.QueryRow(ctx, `SELECT qty FROM inventory.stock_movements WHERE sku_id = $1 AND warehouse_id = $2 AND type = 'OPENING'`, want.sku, want.warehouse).Scan(&opening); err != nil || opening != want.onHand {
			t.Errorf("opening movement of %s in %s = %d (%v), want %d", want.sku, want.warehouse, opening, err, want.onHand)
		}
	}
}
