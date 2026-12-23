package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/mfa"
)

const (
	initialPasswordPath = "/api/v1/auth/password/initial"
	chosenPassword      = "my-own-new-password"
)

type flaggedFixture struct {
	*mfaFixture
	users  *fakeStore
	tokens *fakeTokens
	mfa    fakeMFAStore
}

func newFlaggedFixture(t *testing.T) *flaggedFixture {
	t.Helper()
	authtest.Configure(t)
	vault, err := mfa.NewVault("test-mfa-key-0123456789abcdef012345")
	if err != nil {
		t.Fatal(err)
	}
	f := &flaggedFixture{users: newFakeStore(t), tokens: newFakeTokens(), mfa: fakeMFAStore{}}
	f.mfaFixture = &mfaFixture{now: time.Now(), srv: NewServerFromDeps(Deps{
		Users: f.users, Tokens: f.tokens, DBConnected: true,
		MFA: &MFA{Store: f.mfa, Vault: vault, Required: true},
	})}
	return f
}

func (f *flaggedFixture) flag(id string, flagged bool) {
	u := f.users.byID[id]
	u.MustChangePassword = flagged
	f.users.byID[id] = u
}

func TestATemporaryPasswordOpensOnlyThePasswordChange(t *testing.T) {
	for _, enrolled := range []bool{false, true} {
		f := newFlaggedFixture(t)
		f.flag("staff-wh-hcm", true)
		if enrolled {
			f.mfa["staff-wh-hcm"] = &fakeMFAEntry{}
			f.mfa["staff-wh-hcm"].record.Enabled = true
		}

		rec, login := f.post(t, "/api/v1/auth/login", map[string]string{"email": "wh.hcm@commercelab.vn", "password": testPassword})

		body := rec.Body.String()
		if rec.Code != http.StatusOK || !strings.Contains(body, `"passwordChangeRequired":true`) || login.Data.ChallengeToken == "" {
			t.Fatalf("login: %d %s", rec.Code, body)
		}
		if strings.Contains(body, "accessToken") || strings.Contains(body, "refreshToken") || strings.Contains(body, "mfaRequired") {
			t.Fatalf("the login must hand out nothing else: %s", body)
		}
		for _, path := range []string{"/api/v1/auth/mfa/enroll", "/api/v1/auth/mfa/activate", "/api/v1/auth/mfa/verify"} {
			rec, _ := f.post(t, path, map[string]string{"challengeToken": login.Data.ChallengeToken, "code": "000000"})
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("enrolled=%t %s: %d %s; want 401", enrolled, path, rec.Code, rec.Body.String())
			}
		}
	}
}

func TestTheTemporaryPasswordIsReplacedOnce(t *testing.T) {
	f := newFlaggedFixture(t)
	f.flag("staff-wh-hcm", true)
	_, login := f.post(t, "/api/v1/auth/login", map[string]string{"email": "wh.hcm@commercelab.vn", "password": testPassword})
	token := login.Data.ChallengeToken

	for name, next := range map[string]string{"same as temporary": testPassword, "short": "short", "equals email": "wh.hcm@commercelab.vn"} {
		rec, _ := f.post(t, initialPasswordPath, map[string]string{"challengeToken": token, "newPassword": next})
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "newPassword") {
			t.Fatalf("%s: %d %s; want 422", name, rec.Code, rec.Body.String())
		}
	}
	rec, _ := f.post(t, initialPasswordPath, map[string]string{"challengeToken": token, "newPassword": chosenPassword})
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "accessToken") {
		t.Fatalf("change: %d %s", rec.Code, rec.Body.String())
	}
	rec, _ = f.post(t, initialPasswordPath, map[string]string{"challengeToken": token, "newPassword": "yet-another-password"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("second use: %d %s; want 401", rec.Code, rec.Body.String())
	}
	if _, next := f.post(t, "/api/v1/auth/login", map[string]string{"email": "wh.hcm@commercelab.vn", "password": chosenPassword}); !next.Data.MFARequired {
		t.Fatalf("after the change the sign-in continues to verification: %+v", next.Data)
	}
}

func TestAnUnflaggedChallengeCannotSetAPassword(t *testing.T) {
	f := newFlaggedFixture(t)
	login := f.staffLogin(t)
	rec, _ := f.post(t, initialPasswordPath, map[string]string{"challengeToken": login.Data.ChallengeToken, "newPassword": chosenPassword})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unflagged: %d %s; want 401", rec.Code, rec.Body.String())
	}
	rec, _ = f.post(t, initialPasswordPath, map[string]string{"challengeToken": "nonsense", "newPassword": chosenPassword})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad token: %d; want 401", rec.Code)
	}
}

func TestAFlaggedAccountCannotRefreshASession(t *testing.T) {
	f := newFlaggedFixture(t)
	_, login := f.post(t, "/api/v1/auth/login", map[string]string{"email": "lan@example.com", "password": testPassword})
	if login.Data.AccessToken == "" {
		t.Fatal("expected a session")
	}
	refreshToken, err := auth.SignRefreshToken("staff-wh-hcm", "WAREHOUSE_STAFF", "WH-HCM-01", "rt-flagged")
	if err != nil {
		t.Fatal(err)
	}
	f.flag("staff-wh-hcm", true)
	rec, _ := f.post(t, "/api/v1/auth/refresh", map[string]string{"refreshToken": refreshToken})
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "PASSWORD_CHANGE_REQUIRED") {
		t.Fatalf("refresh: %d %s", rec.Code, rec.Body.String())
	}
}
