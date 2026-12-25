package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/config/configtest"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/password"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/repository"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestAuthLoginMeAndRefreshFlow(t *testing.T) {
	authtest.Configure(t)
	srv := newTestServer(t)

	// 1. Đăng nhập với tài khoản Nhân viên Kho HCM (I08: WarehouseScope = WH-HCM-01)
	loginBody := []byte(`{"email":"wh.hcm@commercelab.vn","password":"Dev-Passw0rd-2026"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(loginBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on login, got %d: %s", rec.Code, rec.Body.String())
	}

	var loginResp struct {
		Message string      `json:"message"`
		Data    UserProfile `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &loginResp); err != nil {
		t.Fatalf("failed to decode login response: %v", err)
	}
	if loginResp.Message != "Signed in" {
		t.Fatalf("expected the English login message, got %q", loginResp.Message)
	}
	if loginResp.Data.WarehouseScope != "WH-HCM-01" || loginResp.Data.AccessToken == "" || loginResp.Data.RefreshToken == "" {
		t.Fatalf("unexpected login data: %+v", loginResp.Data)
	}

	// 2. Gọi GET /api/v1/auth/me bằng Access Token
	meReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	meReq.Header.Set("Authorization", "Bearer "+loginResp.Data.AccessToken)
	meRec := httptest.NewRecorder()
	srv.ServeHTTP(meRec, meReq)

	if meRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on /me, got %d: %s", meRec.Code, meRec.Body.String())
	}

	// 3. Làm mới token qua POST /auth/refresh
	refBody, _ := json.Marshal(map[string]string{"refreshToken": loginResp.Data.RefreshToken})
	refReq := httptest.NewRequest(http.MethodPost, "/auth/refresh", bytes.NewReader(refBody))
	refReq.Header.Set("Content-Type", "application/json")
	refRec := httptest.NewRecorder()
	srv.ServeHTTP(refRec, refReq)

	if refRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on /auth/refresh, got %d: %s", refRec.Code, refRec.Body.String())
	}
}

func TestLoginValidationResponse(t *testing.T) {
	authtest.Configure(t)
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewBufferString(`{"email":""}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var body struct {
		Code          string              `json:"code"`
		Errors        map[string][]string `json:"errors"`
		CorrelationID string              `json:"correlationId"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusUnprocessableEntity || body.Code != "VALIDATION_FAILED" || len(body.Errors["email"]) == 0 || len(body.Errors["password"]) == 0 || body.CorrelationID == "" {
		t.Fatalf("unexpected validation response: %d %+v", rec.Code, body)
	}
}

// fakeStore is an in-memory UserStore for handler tests; production code has no in-memory users.
type fakeStore struct {
	mu        sync.Mutex
	byID      map[string]repository.User
	tokens    *fakeTokens
	addresses *repository.MemoryAddressStore
}

const testPassword = "Dev-Passw0rd-2026"

func newFakeStore(t *testing.T) *fakeStore {
	t.Helper()
	hash, err := password.Hash(testPassword)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	users := []repository.User{
		{ID: "user-lan", Email: "lan@example.com", Name: "Lan", PasswordHash: hash, Role: "CUSTOMER", WarehouseScope: "NONE", IsActive: true, Grants: []repository.RoleGrant{{Role: "CUSTOMER"}}},
		{ID: "staff-wh-hcm", Email: "wh.hcm@commercelab.vn", Name: "Warehouse HCM", PasswordHash: hash, Role: "WAREHOUSE_STAFF", WarehouseScope: "WH-HCM-01", IsActive: true, Grants: []repository.RoleGrant{{Role: "WAREHOUSE_STAFF", WarehouseID: "WH-HCM-01"}}},
		{ID: "user-off", Email: "off@example.com", Name: "Off", PasswordHash: hash, Role: "CUSTOMER", WarehouseScope: "NONE", IsActive: false},
	}
	store := &fakeStore{byID: map[string]repository.User{}}
	for _, u := range users {
		store.byID[u.ID] = u
	}
	return store
}

func (f *fakeStore) Authenticate(_ context.Context, email, plain string) (repository.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.byID {
		if u.Email != normalizeEmail(email) {
			continue
		}
		if ok, _ := password.Verify(plain, u.PasswordHash); ok && u.IsActive && u.DeletedAt == nil {
			return u, nil
		}
	}
	return repository.User{}, repository.ErrInvalidCredentials
}

func (f *fakeStore) Register(_ context.Context, email, plain, fullName string) (repository.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.byID {
		if u.Email == email {
			return repository.User{}, repository.ErrEmailTaken
		}
	}
	hash, err := password.Hash(plain)
	if err != nil {
		return repository.User{}, err
	}
	u := repository.User{ID: fmt.Sprintf("usr-new-%d", len(f.byID)), Email: email, Name: fullName, PasswordHash: hash, Role: "CUSTOMER", WarehouseScope: "NONE", IsActive: true, Grants: []repository.RoleGrant{{Role: "CUSTOMER"}}}
	f.byID[u.ID] = u
	return u, nil
}

func (f *fakeStore) UpdateProfile(_ context.Context, userID string, update repository.ProfileUpdate) (repository.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.byID[userID]
	if !ok {
		return repository.User{}, repository.ErrUserNotFound
	}
	if !u.IsActive || u.DeletedAt != nil {
		return repository.User{}, repository.ErrAccountDeleted
	}
	if update.FullName != nil {
		u.Name = *update.FullName
	}
	if update.Phone != nil {
		u.Phone = *update.Phone
	}
	f.byID[userID] = u
	return u, nil
}

func (f *fakeStore) ChangePassword(_ context.Context, userID, current, next string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.byID[userID]
	if !ok {
		return repository.ErrUserNotFound
	}
	if !u.IsActive || u.DeletedAt != nil {
		return repository.ErrAccountDeleted
	}
	if ok, _ := password.Verify(current, u.PasswordHash); !ok {
		return repository.ErrInvalidCredentials
	}
	hash, err := password.Hash(next)
	if err != nil {
		return err
	}
	u.PasswordHash = hash
	f.byID[userID] = u
	return nil
}

func (f *fakeStore) ReplaceTemporaryPassword(_ context.Context, userID, temporaryHash, next string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.byID[userID]
	if !ok || !u.MustChangePassword || u.PasswordHash != temporaryHash || !u.IsActive || u.DeletedAt != nil {
		return repository.ErrTemporaryPasswordGone
	}
	hash, err := password.Hash(next)
	if err != nil {
		return err
	}
	u.PasswordHash, u.MustChangePassword = hash, false
	f.byID[userID] = u
	return nil
}

func (f *fakeStore) DeleteAndAnonymize(ctx context.Context, userID, currentPassword string) (repository.AccountDeletionResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.byID[userID]
	if !ok {
		return repository.AccountDeletionResult{}, repository.ErrUserNotFound
	}
	if !u.IsActive || u.DeletedAt != nil {
		return repository.AccountDeletionResult{}, repository.ErrAccountDeleted
	}
	if u.Role != "" && u.Role != "CUSTOMER" {
		return repository.AccountDeletionResult{}, repository.ErrStaffCannotSelfDelete
	}
	for _, g := range u.Grants {
		if g.Role != "CUSTOMER" {
			return repository.AccountDeletionResult{}, repository.ErrStaffCannotSelfDelete
		}
	}
	if ok, _ := password.Verify(currentPassword, u.PasswordHash); !ok {
		return repository.AccountDeletionResult{}, repository.ErrInvalidCredentials
	}
	now := time.Now().UTC()
	retentionUntil := now.AddDate(repository.FinancialRetentionYears, 0, 0)
	anonEmail := repository.AnonymizedEmail(userID)
	u.Email = anonEmail
	u.Name = "Deleted User"
	u.Phone = ""
	u.PasswordHash = "!DELETED!"
	u.IsActive = false
	u.DeletedAt = &now
	u.AnonymizedAt = &now
	f.byID[userID] = u
	if f.tokens != nil {
		_ = f.tokens.RevokeAllForUser(ctx, userID)
	}
	if f.addresses != nil {
		if list, err := f.addresses.List(ctx, userID); err == nil {
			for _, a := range list {
				_ = f.addresses.Delete(ctx, userID, a.ID)
			}
		}
	}
	return repository.AccountDeletionResult{
		UserID:          userID,
		AnonymizedEmail: anonEmail,
		ErasedAt:        now,
		RetentionUntil:  retentionUntil,
	}, nil
}

func (f *fakeStore) FindByEmail(_ context.Context, email string) (repository.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.byID {
		if u.Email == normalizeEmail(email) {
			return u, nil
		}
	}
	return repository.User{}, repository.ErrUserNotFound
}

func (f *fakeStore) FindByID(_ context.Context, id string) (repository.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.byID[id]; ok {
		return u, nil
	}
	return repository.User{}, repository.ErrUserNotFound
}

// fakeTokens mimics repository.RefreshRepository in memory (the real one is covered by integration tests).
type fakeTokens struct {
	mu      sync.Mutex
	byHash  map[string]*repository.RefreshTokenRecord
	revoked map[string]bool // token id -> revoked
	family  map[string]string
	expired map[string]bool // token id -> treated as expired
}

func newFakeTokens() *fakeTokens {
	return &fakeTokens{
		byHash:  map[string]*repository.RefreshTokenRecord{},
		revoked: map[string]bool{},
		family:  map[string]string{},
		expired: map[string]bool{},
	}
}

func (f *fakeTokens) Create(_ context.Context, rec repository.RefreshTokenRecord, hash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := rec
	f.byHash[hash] = &cp
	f.family[rec.ID] = rec.FamilyID
	return nil
}

func (f *fakeTokens) Rotate(_ context.Context, presented string, next repository.RefreshTokenRecord, nextHash string) (repository.RefreshTokenRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur, ok := f.byHash[presented]
	if !ok {
		return repository.RefreshTokenRecord{}, repository.ErrRefreshInvalid
	}
	if f.revoked[cur.ID] {
		for id, fam := range f.family {
			if fam == cur.FamilyID {
				f.revoked[id] = true
			}
		}
		return repository.RefreshTokenRecord{}, repository.ErrRefreshReused
	}
	if f.expired[cur.ID] {
		return repository.RefreshTokenRecord{}, repository.ErrRefreshExpired
	}
	f.revoked[cur.ID] = true
	next.UserID, next.FamilyID = cur.UserID, cur.FamilyID
	f.byHash[nextHash] = &next
	f.family[next.ID] = next.FamilyID
	return next, nil
}

func (f *fakeTokens) RevokeFamilyOf(_ context.Context, hash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur, ok := f.byHash[hash]
	if !ok {
		return nil
	}
	for id, fam := range f.family {
		if fam == cur.FamilyID {
			f.revoked[id] = true
		}
	}
	return nil
}

func (f *fakeTokens) RevokeAllForUser(_ context.Context, userID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, rec := range f.byHash {
		if rec.UserID == userID {
			f.revoked[rec.ID] = true
		}
	}
	return nil
}

func newTestServer(t *testing.T) http.Handler {
	t.Helper()
	return NewServer(newFakeStore(t), newFakeTokens(), true)
}

func newOutageServer(t *testing.T) http.Handler {
	t.Helper()
	users := repository.NewUserRepository(unreachablePool(t))
	return NewServer(users, repository.NewRefreshRepository(users), true)
}

func TestLoginRejectsWrongPasswordUnknownEmailAndInactiveUser(t *testing.T) {
	authtest.Configure(t)
	srv := newTestServer(t)
	for name, body := range map[string]string{
		"wrong password": `{"email":"lan@example.com","password":"not-the-password"}`,
		"unknown email":  `{"email":"nobody@example.com","password":"` + testPassword + `"}`,
		"inactive user":  `{"email":"off@example.com","password":"` + testPassword + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "INVALID_CREDENTIALS") {
				t.Fatalf("status = %d, body = %s; want 401 INVALID_CREDENTIALS", rec.Code, rec.Body.String())
			}
		})
	}
}

// unreachablePool is a Postgres pool whose server is down: every query fails with a connection error.
func unreachablePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), "postgres://iam_svc_user:x@127.0.0.1:1/commerce_lab?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestStoreOutageAnswers503InsteadOfSeededUser(t *testing.T) {
	authtest.Configure(t)
	srv := newOutageServer(t)

	refreshToken, err := auth.SignRefreshToken("user-lan", "CUSTOMER", "NONE", "rt-1")
	if err != nil {
		t.Fatalf("sign refresh token: %v", err)
	}
	accessToken, err := auth.SignAccessToken(auth.Identity{UserID: "user-lan", Role: "CUSTOMER", WarehouseScope: "NONE", Roles: []string{"CUSTOMER"}})
	if err != nil {
		t.Fatalf("sign access token: %v", err)
	}

	tests := []struct {
		name   string
		method string
		path   string
		body   string
		bearer string
	}{
		{name: "login", method: http.MethodPost, path: "/api/v1/auth/login", body: `{"email":"lan@example.com","password":"x"}`},
		{name: "refresh", method: http.MethodPost, path: "/auth/refresh", body: `{"refreshToken":"` + refreshToken + `"}`},
		{name: "me", method: http.MethodGet, path: "/api/v1/auth/me", bearer: accessToken},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			if tc.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+tc.bearer)
			}
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)

			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503; body: %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "DEPENDENCY_UNAVAILABLE") {
				t.Fatalf("missing DEPENDENCY_UNAVAILABLE code: %s", rec.Body.String())
			}
		})
	}
}

func TestLoadConfigFailsWithoutJWTSecrets(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	configtest.IsolateFromHostEnvironment(t)
	t.Setenv("JWT_ACCESS_SECRET", "")
	t.Setenv("JWT_REFRESH_SECRET", "short")
	auth.Reset()
	t.Cleanup(auth.Reset)

	_, err := loadConfig()
	if err == nil {
		t.Fatal("expected a configuration error")
	}
	for _, want := range []string{"JWT_ACCESS_SECRET is required", "JWT_REFRESH_SECRET must be at least 32 bytes"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not mention %q", err, want)
		}
	}
	if _, signErr := auth.SignAccessToken(auth.Identity{UserID: "u", Role: "CUSTOMER", WarehouseScope: "NONE"}); signErr == nil {
		t.Fatal("tokens must not work when the configuration is invalid")
	}
}

func TestLoadConfigAcceptsStrongSecrets(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	configtest.IsolateFromHostEnvironment(t)
	t.Setenv("JWT_ACCESS_SECRET", "0123456789abcdef0123456789abcdef")
	t.Setenv("JWT_REFRESH_SECRET", "fedcba9876543210fedcba9876543210")
	t.Setenv("MFA_ENCRYPTION_KEY", "mfa-key-0123456789abcdef0123456789")
	t.Setenv("INTERNAL_SERVICE_TOKEN", "internal-0123456789abcdef0123456789")
	auth.Reset()
	t.Cleanup(auth.Reset)
	t.Cleanup(internalauth.Reset)

	if _, err := loadConfig(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := auth.SignAccessToken(auth.Identity{UserID: "u", Role: "CUSTOMER", WarehouseScope: "NONE"}); err != nil {
		t.Fatalf("tokens must work after a valid configuration: %v", err)
	}
}

func TestLoginTokenAndProfileCarryRolesAndWarehouseScopes(t *testing.T) {
	authtest.Configure(t)
	srv := newTestServer(t)

	rec := postJSON(t, srv, "/api/v1/auth/login", `{"email":"wh.hcm@commercelab.vn","password":"`+testPassword+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data UserProfile `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Data.Roles) != 1 || resp.Data.Roles[0] != "WAREHOUSE_STAFF" || len(resp.Data.WarehouseScopes) != 1 || resp.Data.WarehouseScopes[0] != "WH-HCM-01" {
		t.Fatalf("profile roles/scopes = %v / %v", resp.Data.Roles, resp.Data.WarehouseScopes)
	}
	claims, err := auth.ParseAccessToken(resp.Data.AccessToken)
	if err != nil {
		t.Fatalf("parse access token: %v", err)
	}
	if !claims.HasRole("WAREHOUSE_STAFF") || len(claims.WarehouseScopes) != 1 || claims.WarehouseScopes[0] != "WH-HCM-01" {
		t.Fatalf("token claims roles/scopes = %v / %v", claims.Roles, claims.WarehouseScopes)
	}
}
