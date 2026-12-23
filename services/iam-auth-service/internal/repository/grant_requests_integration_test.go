//go:build integration

package repository

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

func pendingID(t *testing.T, err error) string {
	t.Helper()
	var pending *PendingApprovalError
	if !errors.As(err, &pending) || !errors.Is(err, ErrApprovalRequired) || pending.RequestID == "" {
		t.Fatalf("err = %v, want a pending approval", err)
	}
	return pending.RequestID
}

func (f *adminFixture) grantsOf(t *testing.T, userID string) []string {
	t.Helper()
	u, err := f.repo.users.FindByID(f.ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	return grantNames(u.Grants)
}

func (f *adminFixture) wantGrants(t *testing.T, userID string, want ...string) {
	t.Helper()
	if got := f.grantsOf(t, userID); !slices.Equal(got, append([]string{}, want...)) {
		t.Fatalf("grants = %v, want %v", got, want)
	}
}

func (f *adminFixture) requestOf(t *testing.T, requestID string) GrantRequest {
	t.Helper()
	for _, status := range []string{"PENDING", "APPROVED", "REJECTED", "CLOSED"} {
		list, err := f.repo.ListGrantRequests(f.ctx, status)
		if err != nil {
			t.Fatal(err)
		}
		for _, req := range list {
			if req.ID == requestID {
				return req
			}
		}
	}
	t.Fatalf("request %s is not listed", requestID)
	return GrantRequest{}
}

func (f *adminFixture) requestGrant(t *testing.T, targetID string, grants ...RoleGrant) string {
	t.Helper()
	_, err := f.repo.SetRoles(f.ctx, "staff-admin", targetID, grants, "promotion")
	return pendingID(t, err)
}

func TestASensitiveRoleWaitsForASecondPerson(t *testing.T) {
	f := newAdminFixture(t)
	u := f.createStaff(t, RoleGrant{Role: "SUPPORT_AGENT"}, RoleGrant{Role: "MARKETING"})

	updated, err := f.repo.SetRoles(f.ctx, "staff-admin", u.ID,
		[]RoleGrant{{Role: "SUPPORT_AGENT"}, {Role: "PRODUCT_STAFF"}, {Role: "FINANCE_MGR"}}, "promotion")
	id := pendingID(t, err)

	if updated.HasRole("FINANCE_MGR") {
		t.Fatalf("the sensitive role applied at once: %+v", updated.Grants)
	}
	f.wantGrants(t, u.ID, "PRODUCT_STAFF", "SUPPORT_AGENT")
	req := f.requestOf(t, id)
	if req.Status != "PENDING" || req.MakerUserID != "staff-admin" || req.TargetUserID != u.ID || req.TargetEmail != u.Email ||
		req.MakerName == "" || req.Reason != "promotion" || !slices.Equal(grantNames(req.Grants), []string{"FINANCE_MGR"}) {
		t.Fatalf("request = %+v", req)
	}

	if _, err := f.repo.DecideGrantRequest(f.ctx, "staff-admin", id, true, ""); !errors.Is(err, ErrOwnRequest) {
		t.Fatalf("maker decides = %v", err)
	}
	if _, err := f.repo.DecideGrantRequest(f.ctx, u.ID, id, true, ""); !errors.Is(err, ErrOwnRequest) {
		t.Fatalf("target decides = %v", err)
	}

	tokens := NewRefreshRepository(f.repo.users)
	rec := RefreshTokenRecord{ID: "rt-grant-" + u.ID, UserID: u.ID, FamilyID: "fam-grant-" + u.ID, ExpiresAt: time.Now().Add(time.Hour)}
	if err := tokens.Create(f.ctx, rec, HashToken("raw-"+u.ID)); err != nil {
		t.Fatal(err)
	}
	decided, err := f.repo.DecideGrantRequest(f.ctx, "mgr-ops", id, true, "checked")
	if err != nil || decided.Status != "APPROVED" || decided.CheckerUserID != "mgr-ops" {
		t.Fatalf("approve = %+v, %v", decided, err)
	}
	f.wantGrants(t, u.ID, "FINANCE_MGR", "PRODUCT_STAFF", "SUPPORT_AGENT")
	if _, _, err := (&refreshFixture{repo: tokens, ctx: f.ctx, now: time.Now()}).rotate(t, "raw-"+u.ID); !errors.Is(err, ErrRefreshReused) {
		t.Fatalf("sessions must be revoked on approval, got %v", err)
	}
	log := f.auditOf(t, u.ID)
	if last := log[len(log)-1]; last.event != "ADMIN_ROLE_REQUEST_APPROVED" || last.actor != "mgr-ops" {
		t.Fatalf("audit = %+v", last)
	}
	if _, err := f.repo.DecideGrantRequest(f.ctx, "mgr-ops", id, true, ""); !errors.Is(err, ErrRequestNotPending) {
		t.Fatalf("second decision = %v", err)
	}
	if _, err := f.repo.DecideGrantRequest(f.ctx, "mgr-ops", "RGR-NONE", true, ""); !errors.Is(err, ErrRequestNotFound) {
		t.Fatalf("unknown request = %v", err)
	}
}

func TestARejectedRequestChangesNothing(t *testing.T) {
	f := newAdminFixture(t)
	u := f.createStaff(t, RoleGrant{Role: "SUPPORT_AGENT"})
	id := f.requestGrant(t, u.ID, RoleGrant{Role: "SUPPORT_AGENT"}, RoleGrant{Role: "OPS_MGR"})

	decided, err := f.repo.DecideGrantRequest(f.ctx, "mgr-ops", id, false, "not now")
	if err != nil || decided.Status != "REJECTED" || decided.DecisionNote != "not now" {
		t.Fatalf("reject = %+v, %v", decided, err)
	}
	f.wantGrants(t, u.ID, "SUPPORT_AGENT")
}

func TestAWiderWarehouseManagerGrantWaitsWhileTheOldOneIsRemoved(t *testing.T) {
	f := newAdminFixture(t)
	u := f.createStaff(t, RoleGrant{Role: "MARKETING"})
	first := f.requestGrant(t, u.ID, RoleGrant{Role: "MARKETING"}, RoleGrant{Role: "WAREHOUSE_MGR", WarehouseID: "WH-HCM-01"})
	if _, err := f.repo.DecideGrantRequest(f.ctx, "mgr-ops", first, true, ""); err != nil {
		t.Fatal(err)
	}

	second := f.requestGrant(t, u.ID, RoleGrant{Role: "MARKETING"}, RoleGrant{Role: "WAREHOUSE_MGR", WarehouseID: "WH-HN-01"})

	f.wantGrants(t, u.ID, "MARKETING")
	if got := grantNames(f.requestOf(t, second).Grants); !slices.Equal(got, []string{"WAREHOUSE_MGR@WH-HN-01"}) {
		t.Fatalf("requested = %v", got)
	}
}

func TestANewAccountWithASensitiveRoleExistsWithoutIt(t *testing.T) {
	f := newAdminFixture(t)
	email := fmt.Sprintf("sensitive-%d@commercelab.vn", time.Now().UnixNano())

	u, err := f.repo.CreateStaff(f.ctx, CreateStaffInput{ActorID: "staff-admin", Email: email, FullName: "New Lead",
		Password: "a-long-enough-password", Grants: []RoleGrant{{Role: "SUPPORT_LEAD"}}, Reason: "new hire"})
	id := pendingID(t, err)

	if u.ID == "" || len(u.Grants) != 0 {
		t.Fatalf("user = %+v", u)
	}
	f.wantGrants(t, u.ID)
	if _, err := f.repo.users.Authenticate(f.ctx, email, "a-long-enough-password"); err != nil {
		t.Fatalf("the account must exist: %v", err)
	}
	staff, _, err := f.repo.ListUsers(f.ctx, ListFilter{StaffOnly: true, Limit: 1000})
	if err != nil || !slices.ContainsFunc(staff, func(s User) bool { return s.ID == u.ID }) {
		t.Fatalf("the account waiting for a role must stay in the staff list: %v", err)
	}
	if _, err := f.repo.DecideGrantRequest(f.ctx, "mgr-ops", id, true, ""); err != nil {
		t.Fatal(err)
	}
	f.wantGrants(t, u.ID, "SUPPORT_LEAD")
}

func TestRemovalAndDeactivationCloseTheWaitingRequest(t *testing.T) {
	f := newAdminFixture(t)
	u := f.createStaff(t, RoleGrant{Role: "SUPPORT_AGENT"}, RoleGrant{Role: "MARKETING"})
	first := f.requestGrant(t, u.ID, RoleGrant{Role: "SUPPORT_AGENT"}, RoleGrant{Role: "MARKETING"}, RoleGrant{Role: "FINANCE"})

	if _, err := f.repo.SetRoles(f.ctx, "staff-admin", u.ID, []RoleGrant{{Role: "SUPPORT_AGENT"}}, "left marketing"); err != nil {
		t.Fatalf("a removal applies at once: %v", err)
	}
	f.wantGrants(t, u.ID, "SUPPORT_AGENT")
	if got := f.requestOf(t, first).Status; got != "CLOSED" {
		t.Fatalf("older request = %s", got)
	}

	second := f.requestGrant(t, u.ID, RoleGrant{Role: "SUPPORT_AGENT"}, RoleGrant{Role: "FINANCE"})
	if _, err := f.repo.Deactivate(f.ctx, "staff-admin", u.ID, "left the company"); err != nil {
		t.Fatal(err)
	}
	if got := f.requestOf(t, second).Status; got != "CLOSED" {
		t.Fatalf("request after deactivation = %s", got)
	}
	if _, err := f.repo.DecideGrantRequest(f.ctx, "mgr-ops", second, true, ""); !errors.Is(err, ErrRequestNotPending) {
		t.Fatalf("approving a closed request = %v", err)
	}
}

func (f *adminFixture) withoutOtherApprovers(t *testing.T, actorID string) {
	t.Helper()
	pool := f.repo.users.pool
	rows, err := pool.Query(f.ctx, `
		UPDATE users SET is_active = FALSE
		WHERE is_active AND id <> $1 AND id IN (SELECT user_id FROM user_roles WHERE role IN ('ACCESS_ADMIN', 'OPS_MGR'))
		RETURNING id`, actorID)
	if err != nil {
		t.Fatal(err)
	}
	var disabled []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		disabled = append(disabled, id)
	}
	rows.Close()
	if _, err := pool.Exec(f.ctx, `DELETE FROM approver_bootstrap`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(f.ctx, `UPDATE users SET is_active = TRUE WHERE id = ANY($1)`, disabled); err != nil {
			t.Error(err)
		}
	})
}

func TestTheFirstApproverIsGrantedDirectlyOnlyOnce(t *testing.T) {
	f := newAdminFixture(t)
	first := f.createStaff(t, RoleGrant{Role: "MARKETING"})
	second := f.createStaff(t, RoleGrant{Role: "MARKETING"})
	f.withoutOtherApprovers(t, "staff-admin")

	_, err := f.repo.SetRoles(f.ctx, "staff-admin", first.ID, []RoleGrant{{Role: "FINANCE"}}, "no approver yet")
	if !errors.Is(err, ErrNoApprover) {
		t.Fatalf("a role that cannot approve = %v", err)
	}
	f.wantGrants(t, first.ID, "MARKETING")

	if _, err := f.repo.SetRoles(f.ctx, "staff-admin", first.ID, []RoleGrant{{Role: "OPS_MGR"}}, "first approver"); err != nil {
		t.Fatalf("first approver: %v", err)
	}
	f.wantGrants(t, first.ID, "OPS_MGR")
	if log := f.auditOf(t, first.ID); !slices.ContainsFunc(log, func(r auditRow) bool { return r.event == "ADMIN_ROLES_CHANGED_NO_APPROVER" }) {
		t.Fatalf("audit = %+v", log)
	}

	if _, err := f.repo.users.pool.Exec(f.ctx, `UPDATE users SET is_active = FALSE WHERE id = $1`, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.SetRoles(f.ctx, "staff-admin", second.ID, []RoleGrant{{Role: "OPS_MGR"}}, "again"); !errors.Is(err, ErrNoApprover) {
		t.Fatalf("second bootstrap = %v", err)
	}
	f.wantGrants(t, second.ID, "MARKETING")
}

func TestTheFirstApproverCanBeANewAccount(t *testing.T) {
	f := newAdminFixture(t)
	f.withoutOtherApprovers(t, "staff-admin")

	u := f.createStaff(t, RoleGrant{Role: "OPS_MGR"})

	f.wantGrants(t, u.ID, "OPS_MGR")
	if log := f.auditOf(t, u.ID); !slices.ContainsFunc(log, func(r auditRow) bool { return r.event == "ADMIN_ROLES_CHANGED_NO_APPROVER" }) {
		t.Fatalf("audit = %+v", log)
	}
	if _, err := f.repo.users.pool.Exec(f.ctx, `UPDATE users SET is_active = FALSE WHERE id = $1`, u.ID); err != nil {
		t.Fatal(err)
	}
}
