package dependency

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestACancelledStatementOrLockWaitCountsAsUnavailable(t *testing.T) {
	for _, code := range []string{"57014", "55P03"} {
		if !IsUnavailable(fmt.Errorf("list: %w", &pgconn.PgError{Code: code})) {
			t.Errorf("%s must answer 503", code)
		}
	}
	if IsUnavailable(&pgconn.PgError{Code: "23505"}) {
		t.Error("a constraint violation must keep its own status")
	}
}
