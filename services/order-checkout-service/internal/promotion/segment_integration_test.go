//go:build integration

package promotion

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/db"
)

func TestPostgresKeepsAndRefusesAStoredUnsupportedSegment(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL_ORDERS")
	if dsn == "" {
		t.Skip("DATABASE_URL_ORDERS is not set; run `make test-integration`")
	}
	ctx := context.Background()
	pool, err := db.ConnectPostgres(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store := NewPostgresStore(pool)
	id := fmt.Sprintf("CAMP-SEG%d", time.Now().UnixNano()%1_000_000_000)
	fields := Fields{Code: id, Name: "Segment", DiscountType: TypeFixedAmount, DiscountValue: 1000, TotalQuota: 5, PerCustomerLimit: 1, Status: StatusActive}
	if _, err := store.Create(ctx, id, "integration", fields); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM orders.promotion_campaigns WHERE campaign_id = $1`, id); err != nil {
			t.Error(err)
		}
	})
	if _, err := pool.Exec(ctx, `UPDATE orders.promotion_campaigns SET customer_segment = 'VIP' WHERE campaign_id = $1`, id); err != nil {
		t.Fatal(err)
	}

	kept, err := store.Update(ctx, id, fields)
	if err != nil || kept.CustomerSegment != SegmentVIP {
		t.Fatalf("update without a segment = %q, %v", kept.CustomerSegment, err)
	}
	if err := store.Reserve(ctx, id, "u-1", "O-"+id, 1000, time.Now()); !errors.Is(err, ErrUnsupportedSegment) {
		t.Fatalf("reserve = %v", err)
	}
	fields.CustomerSegment = SegmentNewCustomer
	changed, err := store.Update(ctx, id, fields)
	if err != nil || changed.CustomerSegment != SegmentNewCustomer {
		t.Fatalf("update = %q, %v", changed.CustomerSegment, err)
	}
}
