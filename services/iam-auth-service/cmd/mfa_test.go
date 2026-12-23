package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/mfa"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/repository"
)

type fakeMFAEntry struct {
	record repository.MFARecord
	step   int64
	hashes []string
}

type fakeMFAStore map[string]*fakeMFAEntry

func (f fakeMFAStore) Get(_ context.Context, id string) (repository.MFARecord, error) {
	if e, ok := f[id]; ok {
		return e.record, nil
	}
	return repository.MFARecord{}, repository.ErrMFANotFound
}

func (f fakeMFAStore) SavePending(_ context.Context, id, sealed string) (bool, error) {
	if e, ok := f[id]; ok && e.record.Enabled {
		return false, nil
	}
	f[id] = &fakeMFAEntry{record: repository.MFARecord{SealedSecret: sealed}}
	return true, nil
}

func (f fakeMFAStore) Activate(_ context.Context, id string, step int64, hashes []string) (bool, error) {
	e, ok := f[id]
	if !ok || e.record.Enabled {
		return false, nil
	}
	e.record.Enabled, e.step, e.hashes = true, step, hashes
	return true, nil
}

func (f fakeMFAStore) AdvanceStep(_ context.Context, id string, step int64) (bool, error) {
	e, ok := f[id]
	if !ok || !e.record.Enabled || e.step >= step {
		return false, nil
	}
	e.step = step
	return true, nil
}

func (f fakeMFAStore) ConsumeRecoveryCode(_ context.Context, id, hash string) (bool, error) {
	e, ok := f[id]
	if !ok || !slices.Contains(e.hashes, hash) {
		return false, nil
	}
	e.hashes = slices.DeleteFunc(e.hashes, func(h string) bool { return h == hash })
	return true, nil
}

type mfaFixture struct {
	srv http.Handler
	now time.Time
}

func newMFAFixture(t *testing.T) *mfaFixture {
	t.Helper()
	authtest.Configure(t)
	vault, err := mfa.NewVault("test-mfa-key-0123456789abcdef012345")
	if err != nil {
		t.Fatal(err)
	}
	f := &mfaFixture{now: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)}
	f.srv = NewServerFromDeps(Deps{
		Users: newFakeStore(t), Tokens: newFakeTokens(), DBConnected: true,
		MFA: &MFA{Store: fakeMFAStore{}, Vault: vault, Required: true, Now: func() time.Time { return f.now }},
	})
	return f
}

type mfaReply struct {
	Data struct {
		mfaChallenge
		AccessToken   string   `json:"accessToken"`
		Secret        string   `json:"secret"`
		RecoveryCodes []string `json:"recoveryCodes"`
	} `json:"data"`
}

func (f *mfaFixture) post(t *testing.T, path string, body map[string]string) (*httptest.ResponseRecorder, mfaReply) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	rec := postJSON(t, f.srv, path, string(raw))
	var reply mfaReply
	_ = json.Unmarshal(rec.Body.Bytes(), &reply)
	return rec, reply
}

func (f *mfaFixture) staffLogin(t *testing.T) mfaReply {
	t.Helper()
	_, reply := f.post(t, "/api/v1/auth/login", map[string]string{"email": "wh.hcm@commercelab.vn", "password": testPassword})
	return reply
}

func (f *mfaFixture) code(t *testing.T, secret string) string {
	t.Helper()
	code, err := mfa.CodeAt(secret, f.now)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func TestStaffGetsNoSessionUntilTheSecondFactorIsVerified(t *testing.T) {
	f := newMFAFixture(t)
	login := f.staffLogin(t)
	if !login.Data.MFARequired || login.Data.MFAEnrolled || login.Data.AccessToken != "" {
		t.Fatalf("unexpected login reply %+v", login.Data)
	}
	if _, err := auth.ParseAccessToken(login.Data.ChallengeToken); err == nil {
		t.Fatal("a challenge token must never work as an access token")
	}
	challenge := login.Data.ChallengeToken

	_, enrolled := f.post(t, "/api/v1/auth/mfa/enroll", map[string]string{"challengeToken": challenge})
	code := f.code(t, enrolled.Data.Secret)
	_, activated := f.post(t, "/api/v1/auth/mfa/activate", map[string]string{"challengeToken": challenge, "code": code})
	if len(activated.Data.RecoveryCodes) != 10 {
		t.Fatalf("recovery codes: %v", activated.Data.RecoveryCodes)
	}
	if rec, _ := f.post(t, "/api/v1/auth/mfa/enroll", map[string]string{"challengeToken": challenge}); rec.Code != http.StatusConflict {
		t.Fatalf("enrolling again must be refused, got %d", rec.Code)
	}

	if rec, _ := f.post(t, "/api/v1/auth/mfa/verify", map[string]string{"challengeToken": challenge, "code": code}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a used code must not work again, got %d", rec.Code)
	}
	f.now = f.now.Add(30 * time.Second)
	rec, verified := f.post(t, "/api/v1/auth/mfa/verify", map[string]string{"challengeToken": challenge, "code": f.code(t, enrolled.Data.Secret)})
	if rec.Code != http.StatusOK || verified.Data.AccessToken == "" {
		t.Fatalf("verify: %d %s", rec.Code, rec.Body)
	}

	recovery := map[string]string{"challengeToken": challenge, "recoveryCode": activated.Data.RecoveryCodes[0]}
	if rec, _ := f.post(t, "/api/v1/auth/mfa/verify", recovery); rec.Code != http.StatusOK {
		t.Fatalf("recovery code: %d", rec.Code)
	}
	if rec, _ := f.post(t, "/api/v1/auth/mfa/verify", recovery); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a recovery code works once, got %d", rec.Code)
	}
}

func TestCustomersSignInWithoutASecondFactor(t *testing.T) {
	f := newMFAFixture(t)
	_, reply := f.post(t, "/api/v1/auth/login", map[string]string{"email": "lan@example.com", "password": testPassword})
	if reply.Data.MFARequired || reply.Data.AccessToken == "" {
		t.Fatalf("unexpected reply %+v", reply.Data)
	}
}

func TestMFAIsRequiredOutsideDevUnlessTurnedOff(t *testing.T) {
	for name, tc := range map[string]struct {
		setting     string
		isDev, want bool
	}{
		"production default": {want: true},
		"dev default":        {isDev: true},
		"explicit off":       {setting: "false"},
		"explicit on in dev": {setting: "true", isDev: true, want: true},
		"typo stays secure":  {setting: "flase", want: true},
	} {
		if got := mfaRequired(tc.setting, tc.isDev); got != tc.want {
			t.Errorf("%s: got %v want %v", name, got, tc.want)
		}
	}
}

func TestEnrolmentEndsSessionsCreatedBeforeTheSecondFactor(t *testing.T) {
	authtest.Configure(t)
	vault, err := mfa.NewVault("test-mfa-key-0123456789abcdef012345")
	if err != nil {
		t.Fatal(err)
	}
	users, tokens, store := newFakeStore(t), newFakeTokens(), fakeMFAStore{}
	deps := Deps{Users: users, Tokens: tokens, DBConnected: true, MFA: &MFA{Store: store, Vault: vault, Now: time.Now}}
	f := &mfaFixture{srv: NewServerFromDeps(deps), now: time.Now()}
	old := f.staffLogin(t)
	if old.Data.AccessToken == "" {
		t.Fatal("expected a password-only session while verification is optional")
	}
	var session struct {
		Data tokenPair `json:"data"`
	}
	rec, _ := f.post(t, "/api/v1/auth/login", map[string]string{"email": "wh.hcm@commercelab.vn", "password": testPassword})
	if err := json.Unmarshal(rec.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	deps.MFA.Required = true
	challenge := f.staffLogin(t).Data.ChallengeToken
	_, enrolled := f.post(t, "/api/v1/auth/mfa/enroll", map[string]string{"challengeToken": challenge})
	f.post(t, "/api/v1/auth/mfa/activate", map[string]string{"challengeToken": challenge, "code": f.code(t, enrolled.Data.Secret)})

	if rec := refreshWith(t, f.srv, "/api/v1/auth/refresh", session.Data.RefreshToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a session without a second factor survived enrolment: %d", rec.Code)
	}
}
