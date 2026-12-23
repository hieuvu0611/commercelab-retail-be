//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/domain"
)

func TestTransferPagesAgainstPostgres(t *testing.T) {
	pool := integrationPool(t)
	repo := NewInventoryRepository(pool)
	ctx := context.Background()
	warehouse := uniqueID("WH-PAGE")[:20]
	items := []domain.ReserveLine{{SkuID: seedStock(t, pool, 10), Quantity: 1}}
	for range 3 {
		if _, err := repo.CreateTransfer(ctx, testWarehouse, warehouse, "maker", "", items); err != nil {
			t.Fatal(err)
		}
	}

	seen := map[string]bool{}
	for page, want := range []int{2, 1, 0} {
		list, total, err := repo.ListTransfers(ctx, []string{warehouse}, 2, page*2)
		if err != nil || total != 3 || len(list) != want {
			t.Fatalf("page %d: %d rows of %d, %v", page+1, len(list), total, err)
		}
		for _, transfer := range list {
			seen[transfer.TransferID] = true
		}
	}
	if len(seen) != 3 {
		t.Fatalf("pages overlap: %v", seen)
	}
}
