package main

import (
	"context"
	"log"
	"os"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/config"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/db"
)

const insertVouchers = `
INSERT INTO orders.voucher_campaigns (voucher_code, name, discount_pct, total_quota, per_customer_limit, status)
VALUES
    ('WELCOME10', 'Welcome 10% off', 10, 100, 100, 'ACTIVE'),
    ('LASTONE10', 'Last single use 10% off (SC10)', 10, 1, 1, 'ACTIVE')
ON CONFLICT (voucher_code) DO NOTHING`

const insertCampaigns = `
INSERT INTO orders.promotion_campaigns (
    campaign_id, code, name, discount_type, discount_value, max_discount_vnd, min_order_vnd,
    eligible_sku_ids, auto_apply, stackable, priority, total_quota, budget_vnd, per_customer_limit, created_by
) VALUES
    ('CAMP-TIER1M', 'TIER1M5', 'Auto 5% Off Orders >= 1,000,000 VND', 'PERCENT', 5, 100000, 1000000,
     '[]'::jsonb, TRUE, TRUE, 50, 1000, 100000000, 5, 'seed'),
    ('CAMP-GEAR15', 'GEAR15', 'Outdoor & Travel Gear 15% Off (Max 150k)', 'PERCENT', 15, 150000, 300000,
     '["SKU-BALO-BLACK-20L","SKU-BOTTLE-BLUE-500ML"]'::jsonb, FALSE, FALSE, 10, 500, 50000000, 2, 'seed')
ON CONFLICT (campaign_id) DO NOTHING`

func main() {
	appEnv := os.Getenv(config.AppEnvVar)
	if !config.IsDev() && appEnv != "staging" {
		log.Fatalf("[seed-demo] demo vouchers are allowed only with %s=dev or staging, got %q", config.AppEnvVar, appEnv)
	}
	dsn := config.EnvOrDefault("DATABASE_URL_ORDERS", "postgres://order_svc_user:order_secret@localhost:5432/commerce_lab?sslmode=disable&search_path=orders")

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	pool, err := db.ConnectPostgres(ctx, dsn)
	if err != nil {
		log.Fatalf("[seed-demo] postgres is required: %v", err)
	}
	defer pool.Close()

	var created int64
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		for _, statement := range []string{insertVouchers, insertCampaigns} {
			tag, err := tx.Exec(ctx, statement)
			if err != nil {
				return err
			}
			created += tag.RowsAffected()
		}
		return nil
	})
	if err != nil {
		log.Fatalf("[seed-demo] failed: %v", err)
	}
	log.Printf("[seed-demo] created %d demo vouchers and campaigns", created)
}
