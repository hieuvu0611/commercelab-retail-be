package domain

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func pendingAdjustment(qty, amount int64) StockAdjustment {
	return StockAdjustment{MakerID: "maker", Status: "PENDING_APPROVAL", DiffQty: qty, DiffAmountVND: amount}
}

func TestRequiresJointApproval(t *testing.T) {
	cases := []struct {
		name        string
		qty, amount int64
		want        bool
	}{
		{"five units and two million", 5, 2_000_000, false},
		{"five units short at the amount limit", -5, -2_000_000, false},
		{"six units", 6, 0, true},
		{"six units short", -6, 0, true},
		{"amount above the limit", 1, 2_000_001, true},
		{"amount short above the limit", -1, -2_000_001, true},
	}
	for _, tc := range cases {
		if got := RequiresJointApproval(pendingAdjustment(tc.qty, tc.amount)); got != tc.want {
			t.Errorf("%s: joint = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestJointApprovalRole(t *testing.T) {
	first := pendingAdjustment(-6, 0)
	second := first
	second.FirstCheckerID, second.FirstCheckerRole = "ops-1", "OPS_MGR"

	cases := []struct {
		name     string
		adj      StockAdjustment
		approver string
		roles    []string
		role     string
		err      error
	}{
		{"operations first", first, "ops-1", []string{"OPS_MGR"}, "OPS_MGR", nil},
		{"finance first", first, "fin-1", []string{"FINANCE_MGR"}, "FINANCE_MGR", nil},
		{"finance second", second, "fin-1", []string{"FINANCE_MGR"}, "FINANCE_MGR", nil},
		{"same person twice", second, "ops-1", []string{"OPS_MGR", "FINANCE_MGR"}, "", ErrSecondApproverRequired},
		{"same role twice", second, "ops-2", []string{"OPS_MGR"}, "", ErrJointApprovalRole},
		{"warehouse manager", first, "wh-1", []string{"WAREHOUSE_MGR"}, "", ErrJointApprovalRole},
	}
	for _, tc := range cases {
		role, err := JointApprovalRole(tc.adj, tc.approver, tc.roles)
		if role != tc.role || !errors.Is(err, tc.err) {
			t.Errorf("%s: got (%q, %v), want (%q, %v)", tc.name, role, err, tc.role, tc.err)
		}
	}
}

func TestWhoMayDecideAnAdjustment(t *testing.T) {
	large := pendingAdjustment(-6, 0)
	small := pendingAdjustment(-5, -2_000_000)

	if err := CanApproveAdjustment(small, "wh-1", []string{"WAREHOUSE_MGR"}); err != nil {
		t.Errorf("one warehouse manager decides a small adjustment: %v", err)
	}
	if err := CanApproveAdjustment(large, "wh-1", []string{"WAREHOUSE_MGR"}); !errors.Is(err, ErrJointApprovalRole) {
		t.Errorf("warehouse manager on a large adjustment: %v", err)
	}
	for _, role := range []string{"OPS_MGR", "FINANCE_MGR"} {
		if err := CanApproveAdjustment(large, "checker", []string{role}); err != nil {
			t.Errorf("%s decides a large adjustment: %v", role, err)
		}
		if err := CanApproveAdjustment(large, "maker", []string{role}); err == nil {
			t.Errorf("the requester must not decide, role %s", role)
		}
	}
}

func TestStockAdjustmentJSONSaysWhetherItNeedsTwoApprovals(t *testing.T) {
	adj := pendingAdjustment(-6, 0)
	adj.FirstCheckerID, adj.FirstCheckerRole = "ops-1", "OPS_MGR"
	raw, err := json.Marshal(adj)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"requiresJointApproval":true`, `"firstCheckerId":"ops-1"`, `"firstCheckerRole":"OPS_MGR"`, `"diffQty":-6`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("%s missing in %s", want, raw)
		}
	}
}
