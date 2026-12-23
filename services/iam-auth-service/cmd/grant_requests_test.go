package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/repository"
)

var opsIdentity = auth.Identity{UserID: "mgr-ops", Roles: []string{"OPS_MGR"}}

func TestRoleRequestsAreForAccessAdminsAndOperations(t *testing.T) {
	authtest.Configure(t)
	fake := &fakeAdmin{requests: []repository.GrantRequest{{
		ID: "rgr-1", TargetUserID: "usr-1", TargetName: "New Lead", TargetEmail: "lead@commercelab.vn",
		Grants: []repository.RoleGrant{{Role: "FINANCE_MGR"}}, Reason: "promotion", MakerUserID: "staff-admin",
		MakerName: "Access Administrator", Status: "PENDING", CreatedAt: time.Unix(0, 0).UTC(),
	}}}
	srv := adminServer(t, fake)
	const list, decide = "/api/v1/admin/role-requests", "/api/v1/admin/role-requests/rgr-1/decide"

	for _, path := range []string{list, decide} {
		method := http.MethodGet
		if path == decide {
			method = http.MethodPost
		}
		if rec := authedRequest(t, srv, method, path, bearerOf(t, financeIdentity), `{"action":"APPROVE"}`); rec.Code != http.StatusForbidden {
			t.Fatalf("finance %s: %d; want 403", path, rec.Code)
		}
	}
	for _, id := range []auth.Identity{adminIdentity, opsIdentity} {
		rec := authedRequest(t, srv, http.MethodGet, list, bearerOf(t, id), "")
		body := rec.Body.String()
		if rec.Code != http.StatusOK || !strings.Contains(body, `"requestId":"rgr-1"`) || !strings.Contains(body, `"targetName":"New Lead"`) ||
			!strings.Contains(body, `"makerUserId":"staff-admin"`) || !strings.Contains(body, `"role":"FINANCE_MGR"`) {
			t.Fatalf("list: %d %s", rec.Code, body)
		}
	}
	rec := authedRequest(t, srv, http.MethodPost, decide, bearerOf(t, opsIdentity), `{"action":"REJECT","note":" not now "}`)
	if rec.Code != http.StatusOK || fake.decisions[len(fake.decisions)-1] != "mgr-ops:rgr-1:false:not now" {
		t.Fatalf("decide: %d %v", rec.Code, fake.decisions)
	}
	if rec := authedRequest(t, srv, http.MethodPost, decide, bearerOf(t, opsIdentity), `{"action":"MAYBE"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad action: %d", rec.Code)
	}
	if rec := authedRequest(t, srv, http.MethodGet, list+"?status=NOPE", bearerOf(t, opsIdentity), ""); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad status: %d", rec.Code)
	}
}

func TestRoleRequestRefusalsHaveACode(t *testing.T) {
	authtest.Configure(t)
	cases := map[string]struct {
		err    error
		status int
		code   string
	}{
		"own request": {repository.ErrOwnRequest, http.StatusForbidden, "CANNOT_APPROVE_OWN_REQUEST"},
		"closed":      {repository.ErrRequestNotPending, http.StatusConflict, "REQUEST_NOT_PENDING"},
		"unknown":     {repository.ErrRequestNotFound, http.StatusNotFound, "REQUEST_NOT_FOUND"},
		"duplicate":   {repository.ErrRequestAlreadyPending, http.StatusConflict, "REQUEST_ALREADY_PENDING"},
		"no approver": {repository.ErrNoApprover, http.StatusConflict, "NO_APPROVER_AVAILABLE"},
	}
	for name, tc := range cases {
		srv := adminServer(t, &fakeAdmin{err: tc.err})
		rec := authedRequest(t, srv, http.MethodPost, "/api/v1/admin/role-requests/rgr-1/decide", bearerOf(t, opsIdentity), `{"action":"APPROVE"}`)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
}

func TestAPendedGrantIsAnsweredWithTheRequestID(t *testing.T) {
	authtest.Configure(t)
	srv := adminServer(t, &fakeAdmin{pendingRequestID: "rgr-9"})

	rec := authedRequest(t, srv, http.MethodPut, "/api/v1/admin/users/usr-1/roles", bearerOf(t, adminIdentity),
		`{"roles":[{"role":"FINANCE_MGR"}],"reason":"promotion"}`)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"pendingRequestId":"rgr-9"`) {
		t.Fatalf("set roles: %d %s", rec.Code, rec.Body.String())
	}
	rec = authedRequest(t, srv, http.MethodPost, "/api/v1/admin/users", bearerOf(t, adminIdentity), validCreate)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"pendingRequestId":"rgr-9"`) {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
}
