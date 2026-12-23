//go:build integration

package refundwatch

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/db"
)

func TestPostgresRefundWatchStore(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL_NOTIFICATIONS")
	if dsn == "" {
		t.Skip("DATABASE_URL_NOTIFICATIONS is not set; run `make test-integration`")
	}
	pool, err := db.ConnectPostgres(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(pool.Close)
	storeContract(t, NewPostgresStore(pool), fmt.Sprintf("IT-%d-", time.Now().UnixNano()))
}
