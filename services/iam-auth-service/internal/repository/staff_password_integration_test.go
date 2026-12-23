//go:build integration

package repository

import (
	"errors"
	"testing"
	"time"
)

const temporaryPassword = "a-temporary-password"

func (f *adminFixture) pendingHashes(t *testing.T, targetID string) int {
	t.Helper()
	var n int
	if err := f.repo.users.pool.QueryRow(f.ctx,
		`SELECT count(*) FROM role_grant_requests WHERE target_user_id = $1 AND password_hash IS NOT NULL`, targetID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *adminFixture) wantSignIn(t *testing.T, email, plain string, mustChange bool) {
	t.Helper()
	u, err := f.repo.users.Authenticate(f.ctx, email, plain)
	if err != nil {
		t.Fatalf("sign in: %v", err)
	}
	if u.MustChangePassword != mustChange {
		t.Fatalf("mustChangePassword = %t, want %t", u.MustChangePassword, mustChange)
	}
}

func (f *adminFixture) wantRefused(t *testing.T, email, plain string) {
	t.Helper()
	if _, err := f.repo.users.Authenticate(f.ctx, email, plain); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("sign in = %v, want refused", err)
	}
}

func TestResettingAPlainStaffPasswordAppliesAtOnce(t *testing.T) {
	f := newAdminFixture(t)
	u := f.createStaff(t, RoleGrant{Role: "MARKETING"})
	tokens := NewRefreshRepository(f.repo.users)
	rec := RefreshTokenRecord{ID: "rt-reset-" + u.ID, UserID: u.ID, FamilyID: "fam-reset-" + u.ID, ExpiresAt: time.Now().Add(time.Hour)}
	if err := tokens.Create(f.ctx, rec, HashToken("raw-"+u.ID)); err != nil {
		t.Fatal(err)
	}

	if _, err := f.repo.ResetStaffPassword(f.ctx, "staff-admin", u.ID, temporaryPassword, "locked out", false); err != nil {
		t.Fatalf("reset: %v", err)
	}

	f.wantRefused(t, u.Email, "a-long-enough-password")
	f.wantSignIn(t, u.Email, temporaryPassword, true)
	var live int
	if err := f.repo.users.pool.QueryRow(f.ctx, `SELECT count(*) FROM refresh_tokens WHERE user_id = $1 AND revoked_at IS NULL`, u.ID).Scan(&live); err != nil || live != 0 {
		t.Fatalf("live sessions = %d err=%v", live, err)
	}
	log := f.auditOf(t, u.ID)
	last := log[len(log)-1]
	if last.event != "ADMIN_PASSWORD_RESET" || last.actor != "staff-admin" || last.reason != "locked out" {
		t.Fatalf("audit = %+v", last)
	}
}

func TestReactivationGivesANewPassword(t *testing.T) {
	f := newAdminFixture(t)
	u := f.createStaff(t, RoleGrant{Role: "MARKETING"})
	if _, err := f.repo.ResetStaffPassword(f.ctx, "staff-admin", u.ID, temporaryPassword, "return", true); !errors.Is(err, ErrAccountActive) {
		t.Fatalf("reactivate an active account = %v", err)
	}
	if _, err := f.repo.Deactivate(f.ctx, "staff-admin", u.ID, "left"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.ResetStaffPassword(f.ctx, "staff-admin", u.ID, temporaryPassword, "locked out", false); !errors.Is(err, ErrAccountInactive) {
		t.Fatalf("reset an inactive account = %v", err)
	}

	updated, err := f.repo.ResetStaffPassword(f.ctx, "staff-admin", u.ID, temporaryPassword, "return", true)
	if err != nil || !updated.IsActive {
		t.Fatalf("reactivate = %+v %v", updated, err)
	}
	f.wantRefused(t, u.Email, "a-long-enough-password")
	f.wantSignIn(t, u.Email, temporaryPassword, true)
}

func TestPasswordActionsAreRefusedForOtherAccounts(t *testing.T) {
	f := newAdminFixture(t)
	customer, err := f.repo.users.Register(f.ctx, "reset-"+time.Now().Format("150405.000000000")+"@example.com", "a-long-enough-password", "Customer")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.ResetStaffPassword(f.ctx, "staff-admin", customer.ID, temporaryPassword, "locked out", false); !errors.Is(err, ErrNotStaffAccount) {
		t.Fatalf("customer = %v", err)
	}
	if _, err := f.repo.users.DeleteAndAnonymize(f.ctx, customer.ID, "a-long-enough-password"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.ResetStaffPassword(f.ctx, "staff-admin", customer.ID, temporaryPassword, "locked out", true); !errors.Is(err, ErrAccountDeleted) {
		t.Fatalf("erased = %v", err)
	}
	if _, err := f.repo.ResetStaffPassword(f.ctx, "staff-admin", "usr-missing", temporaryPassword, "locked out", false); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("unknown = %v", err)
	}
	if _, err := f.repo.ResetStaffPassword(f.ctx, customer.ID, customer.ID, temporaryPassword, "locked out", false); !errors.Is(err, ErrSelfModification) {
		t.Fatalf("self = %v", err)
	}
}

func TestASensitiveAccountNeedsASecondPerson(t *testing.T) {
	f := newAdminFixture(t)
	approver := f.createStaff(t, RoleGrant{Role: "MARKETING"})
	if _, err := f.repo.users.pool.Exec(f.ctx, `INSERT INTO user_roles (user_id, role) VALUES ($1, 'OPS_MGR')`, approver.ID); err != nil {
		t.Fatal(err)
	}
	u := f.createStaff(t, RoleGrant{Role: "MARKETING"})
	if _, err := f.repo.users.pool.Exec(f.ctx, `INSERT INTO user_roles (user_id, role) VALUES ($1, 'FINANCE')`, u.ID); err != nil {
		t.Fatal(err)
	}

	_, err := f.repo.ResetStaffPassword(f.ctx, "staff-admin", u.ID, temporaryPassword, "locked out", false)
	id := pendingID(t, err)
	f.wantSignIn(t, u.Email, "a-long-enough-password", false)
	f.wantRefused(t, u.Email, temporaryPassword)
	req := f.requestOf(t, id)
	if req.Action != RequestActionPasswordReset || req.Status != GrantRequestPending || len(req.Grants) != 0 || f.pendingHashes(t, u.ID) != 1 {
		t.Fatalf("request = %+v", req)
	}
	for _, decider := range []string{"staff-admin", u.ID} {
		if _, err := f.repo.DecideGrantRequest(f.ctx, decider, id, true, ""); !errors.Is(err, ErrOwnRequest) {
			t.Fatalf("%s decides = %v", decider, err)
		}
	}

	if _, err := f.repo.DecideGrantRequest(f.ctx, approver.ID, id, true, "checked"); err != nil {
		t.Fatalf("approve: %v", err)
	}

	f.wantRefused(t, u.Email, "a-long-enough-password")
	f.wantSignIn(t, u.Email, temporaryPassword, true)
	f.wantGrants(t, u.ID, "FINANCE", "MARKETING")
	if n := f.pendingHashes(t, u.ID); n != 0 {
		t.Fatalf("stored hashes after the decision = %d", n)
	}
}

func TestARejectedOrClosedPasswordRequestKeepsNoHash(t *testing.T) {
	f := newAdminFixture(t)
	approver := f.createStaff(t, RoleGrant{Role: "MARKETING"})
	if _, err := f.repo.users.pool.Exec(f.ctx, `INSERT INTO user_roles (user_id, role) VALUES ($1, 'OPS_MGR')`, approver.ID); err != nil {
		t.Fatal(err)
	}
	u := f.createStaff(t, RoleGrant{Role: "MARKETING"})
	if _, err := f.repo.users.pool.Exec(f.ctx, `INSERT INTO user_roles (user_id, role) VALUES ($1, 'SUPPORT_LEAD')`, u.ID); err != nil {
		t.Fatal(err)
	}

	_, err := f.repo.ResetStaffPassword(f.ctx, "staff-admin", u.ID, temporaryPassword, "locked out", false)
	if _, err := f.repo.DecideGrantRequest(f.ctx, approver.ID, pendingID(t, err), false, "not now"); err != nil {
		t.Fatal(err)
	}
	if n := f.pendingHashes(t, u.ID); n != 0 {
		t.Fatalf("hashes after rejection = %d", n)
	}

	_, err = f.repo.ResetStaffPassword(f.ctx, "staff-admin", u.ID, temporaryPassword, "locked out", false)
	id := pendingID(t, err)
	if _, err := f.repo.Deactivate(f.ctx, "staff-admin", u.ID, "left"); err != nil {
		t.Fatal(err)
	}
	if req := f.requestOf(t, id); req.Status != GrantRequestClosed || f.pendingHashes(t, u.ID) != 0 {
		t.Fatalf("request = %+v", req)
	}
	_, err = f.repo.ResetStaffPassword(f.ctx, "staff-admin", u.ID, temporaryPassword, "back", true)
	if _, err := f.repo.DecideGrantRequest(f.ctx, approver.ID, pendingID(t, err), true, ""); err != nil {
		t.Fatalf("approve reactivation: %v", err)
	}
	f.wantSignIn(t, u.Email, temporaryPassword, true)
}

func TestASensitiveResetNeedsAnotherApprover(t *testing.T) {
	f := newAdminFixture(t)
	u := f.createStaff(t, RoleGrant{Role: "MARKETING"})
	if _, err := f.repo.users.pool.Exec(f.ctx, `INSERT INTO user_roles (user_id, role) VALUES ($1, 'FINANCE')`, u.ID); err != nil {
		t.Fatal(err)
	}
	f.withoutOtherApprovers(t, "staff-admin")

	if _, err := f.repo.ResetStaffPassword(f.ctx, "staff-admin", u.ID, temporaryPassword, "locked out", false); !errors.Is(err, ErrNoApprover) {
		t.Fatalf("err = %v, want no approver", err)
	}
	f.wantSignIn(t, u.Email, "a-long-enough-password", false)
}

func TestTheTemporaryPasswordIsReplacedOnlyOnce(t *testing.T) {
	f := newAdminFixture(t)
	u := f.createStaff(t, RoleGrant{Role: "MARKETING"})
	reset, err := f.repo.ResetStaffPassword(f.ctx, "staff-admin", u.ID, temporaryPassword, "locked out", false)
	if err != nil {
		t.Fatal(err)
	}

	if err := f.repo.users.ReplaceTemporaryPassword(f.ctx, u.ID, reset.PasswordHash, "my-own-new-password"); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if err := f.repo.users.ReplaceTemporaryPassword(f.ctx, u.ID, reset.PasswordHash, "yet-another-password"); !errors.Is(err, ErrTemporaryPasswordGone) {
		t.Fatalf("second replace = %v", err)
	}
	f.wantSignIn(t, u.Email, "my-own-new-password", false)
	log := f.auditOf(t, u.ID)
	if log[len(log)-1].event != "PASSWORD_CHANGED" {
		t.Fatalf("audit = %+v", log)
	}
}
