package approvalfeed

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
)

const token = "test-internal-token-0123456789abcdef"

func serve(t *testing.T, path, data string) string {
	t.Helper()
	t.Cleanup(internalauth.Reset)
	if err := internalauth.Configure(token); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path || r.Header.Get(internalauth.Header) != token {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":` + data + `}`))
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestRefundRequestsNameTheRolesThatMayApprove(t *testing.T) {
	url := serve(t, "/api/v1/backoffice/approval-feed", `[
		{"approvalId":"A-SMALL","requestType":"EXCEPTION_REFUND","amountVnd":500000,"status":"PENDING","makerUserId":"m","changedAt":"2026-12-24T01:00:00Z","createdAt":"2026-12-24T01:00:00Z"},
		{"approvalId":"A-LARGE","requestType":"RETURN_REFUND","amountVnd":500001,"status":"APPROVED","makerUserId":"m","changedAt":"2026-12-24T01:00:00Z","createdAt":"2026-12-24T01:00:00Z"},
		{"approvalId":"A-PAID","requestType":"RETURN_REFUND","amountVnd":600000,"status":"EXECUTED","makerUserId":"m","changedAt":"2026-12-24T03:00:00Z","createdAt":"2026-12-24T02:00:00Z"},
		{"approvalId":"A-PO","requestType":"PURCHASE_ORDER","amountVnd":1,"status":"PENDING","makerUserId":"m","changedAt":"2026-12-24T01:00:00Z","createdAt":"2026-12-24T01:00:00Z"}]`)

	got, err := NewRefunds(url).Requests(context.Background())
	if err != nil || len(got) != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	if got[0].Status != StatusPending || !slices.Equal(got[0].Approvers, []string{"SUPPORT_LEAD"}) || got[0].MakerID != "m" {
		t.Fatalf("small = %+v", got[0])
	}
	if got[1].Status != StatusApproved || !slices.Equal(got[1].Approvers, []string{"OPS_MGR", "FINANCE_MGR"}) || !got[1].PaymentDue {
		t.Fatalf("large = %+v", got[1])
	}
	if got[2].Status != StatusApproved || got[2].PaymentDue || got[2].ChangedAt.Hour() != 2 {
		t.Fatalf("paid = %+v", got[2])
	}
}

func TestStockAdjustmentsNameTheRolesStillNeeded(t *testing.T) {
	url := serve(t, "/api/v1/inventory/internal/adjustments", `[
		{"adjustmentId":"S","status":"PENDING_APPROVAL","makerId":"m","requiresJointApproval":false},
		{"adjustmentId":"L","status":"PENDING_APPROVAL","makerId":"m","requiresJointApproval":true},
		{"adjustmentId":"H","status":"PENDING_APPROVAL","makerId":"m","requiresJointApproval":true,"firstCheckerRole":"OPS_MGR"},
		{"adjustmentId":"R","status":"REJECTED","makerId":"m","requiresJointApproval":false}]`)

	got, err := NewAdjustments(url).Requests(context.Background())
	if err != nil || len(got) != 4 {
		t.Fatalf("%+v %v", got, err)
	}
	for i, want := range [][]string{{"WAREHOUSE_MGR"}, {"OPS_MGR", "FINANCE_MGR"}, {"FINANCE_MGR"}} {
		if got[i].Status != StatusPending || !slices.Equal(got[i].Approvers, want) || got[i].PaymentDue {
			t.Fatalf("%d = %+v, want approvers %v", i, got[i], want)
		}
	}
	if got[3].Status != StatusRejected {
		t.Fatalf("rejected = %+v", got[3])
	}
}
