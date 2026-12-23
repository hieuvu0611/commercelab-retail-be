package peers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
)

func TestLookupsUseTheInternalTokenAndReportUnknownOrders(t *testing.T) {
	if err := internalauth.Configure("internal-test-secret"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(internalauth.Reset)
	srv := httptest.NewServer(internalauth.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/orders/internal/O-1/owner":
			_, _ = w.Write([]byte(`{"data":{"userId":"user-lan","paymentMethod":"COD","channel":"ONLINE"}}`))
		case "/api/v1/users/internal/by-role/OPS_MGR":
			_, _ = w.Write([]byte(`{"data":["mgr-ops"]}`))
		case "/api/v1/orders/internal/O-DOWN/owner":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})))
	defer srv.Close()
	client := New(srv.URL, srv.URL)
	ctx := context.Background()

	owner, err := client.Owner(ctx, "O-1")
	if err != nil || owner != (Owner{UserID: "user-lan", PaymentMethod: "COD", Channel: "ONLINE"}) {
		t.Fatalf("owner = %+v, %v", owner, err)
	}
	if _, err := client.Owner(ctx, "O-NONE"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown order = %v", err)
	}
	if _, err := client.Owner(ctx, "O-DOWN"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("broken peer = %v", err)
	}
	ids, err := client.StaffByRole(ctx, "OPS_MGR")
	if err != nil || !slices.Equal(ids, []string{"mgr-ops"}) {
		t.Fatalf("staff = %v, %v", ids, err)
	}
}
