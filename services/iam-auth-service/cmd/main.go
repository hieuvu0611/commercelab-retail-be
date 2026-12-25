package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-redis/redis/v8"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/config"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/db"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/httpserver"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/mail"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/middleware"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/migrate"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/outbox"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/ratelimit"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/redact"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/request"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/telemetry"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/audit"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/mfa"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/repository"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/migrations"
)

type UserProfile struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Email           string   `json:"email"`
	Phone           string   `json:"phone,omitempty"`
	Role            string   `json:"role"`
	WarehouseScope  string   `json:"warehouseScope"`
	AccessToken     string   `json:"accessToken,omitempty"`
	RefreshToken    string   `json:"refreshToken,omitempty"`
	Roles           []string `json:"roles"`
	WarehouseScopes []string `json:"warehouseScopes"`
}

// UserStore is what the HTTP handlers need from the user repository.
type UserStore interface {
	Authenticate(ctx context.Context, email, password string) (repository.User, error)
	FindByID(ctx context.Context, id string) (repository.User, error)
	FindByEmail(ctx context.Context, email string) (repository.User, error)
	Register(ctx context.Context, email, password, fullName string) (repository.User, error)
	UpdateProfile(ctx context.Context, userID string, update repository.ProfileUpdate) (repository.User, error)
	ChangePassword(ctx context.Context, userID, current, next string) error
	DeleteAndAnonymize(ctx context.Context, userID, currentPassword string) (repository.AccountDeletionResult, error)
	ReplaceTemporaryPassword(ctx context.Context, userID, temporaryHash, newPassword string) error
}

// issueSession starts a new refresh-token family for u, signs an access token and returns the profile
// the clients receive. It writes the error response itself and returns false on failure.
func issueSession(w http.ResponseWriter, r *http.Request, tokens TokenStore, u repository.User) (UserProfile, bool) {
	accessTok, err := auth.SignAccessToken(u.Identity())
	if err != nil {
		response.Error(w, r, http.StatusInternalServerError, "TOKEN_SIGN_ERROR", "Could not create the access token", nil)
		return UserProfile{}, false
	}
	tokenID, errID := repository.NewTokenID("rt-")
	familyID, errFam := repository.NewTokenID("fam-")
	if errID != nil || errFam != nil {
		response.Error(w, r, http.StatusInternalServerError, "TOKEN_SIGN_ERROR", "Could not create the refresh token", nil)
		return UserProfile{}, false
	}
	refreshTok, rec, err := signRefresh(u, tokenID, familyID)
	if err != nil {
		response.Error(w, r, http.StatusInternalServerError, "TOKEN_SIGN_ERROR", "Could not create the refresh token", nil)
		return UserProfile{}, false
	}
	if err := tokens.Create(r.Context(), rec, repository.HashToken(refreshTok)); err != nil {
		if dependency.IsUnavailable(err) {
			dependency.WriteUnavailable(w, r, err)
		} else {
			response.Error(w, r, http.StatusInternalServerError, "TOKEN_STORE_ERROR", "Could not create the session", nil)
		}
		return UserProfile{}, false
	}
	return UserProfile{
		ID:              u.ID,
		Name:            u.Name,
		Email:           u.Email,
		Role:            u.Role,
		WarehouseScope:  u.WarehouseScope,
		Roles:           u.Identity().Roles,
		WarehouseScopes: u.Identity().WarehouseScopes,
		AccessToken:     accessTok,
		RefreshToken:    refreshTok,
	}, true
}

// TokenStore persists hashed refresh tokens (implemented by repository.RefreshRepository).
type TokenStore interface {
	Create(ctx context.Context, rec repository.RefreshTokenRecord, tokenHash string) error
	Rotate(ctx context.Context, presentedHash string, next repository.RefreshTokenRecord, nextHash string) (repository.RefreshTokenRecord, error)
	RevokeFamilyOf(ctx context.Context, tokenHash string) error
	RevokeAllForUser(ctx context.Context, userID string) error
}

// refreshTokenTTL is how long a refresh token stays valid (D-03: 7 days).
const refreshTokenTTL = 7 * 24 * time.Hour

// signRefresh signs a refresh token for u with the given token id and returns it with its stored record.
func signRefresh(u repository.User, tokenID, familyID string) (string, repository.RefreshTokenRecord, error) {
	token, err := auth.SignRefreshToken(u.ID, u.Role, u.WarehouseScope, tokenID)
	if err != nil {
		return "", repository.RefreshTokenRecord{}, err
	}
	return token, repository.RefreshTokenRecord{
		ID: tokenID, UserID: u.ID, FamilyID: familyID, ExpiresAt: time.Now().UTC().Add(refreshTokenTTL),
	}, nil
}

// Deps are the collaborators of the IAM handler. Admin, Limiter and Audit are optional: without a Limiter
// nothing is rate limited, without Audit nothing is recorded, without Admin the administration API is absent.
type Deps struct {
	Users  UserStore
	Tokens TokenStore
	Admin  AdminStore
	// Addresses serves the customer address book; without it the endpoints are absent.
	Addresses          repository.AddressStore
	Staff              StaffDirectory
	Recovery           *Recovery
	MFA                *MFA
	Limiter            ratelimit.Limiter
	RegisterLimit      ratelimit.Limiter
	SignInAddressLimit ratelimit.Limiter
	RefreshLimit       ratelimit.Limiter
	AuditLog           AuditReader
	Audit              audit.Recorder
	DBConnected        bool
}

// NewServer builds the IAM handler without the administration API, rate limiting or auditing.
func NewServer(repo UserStore, tokens TokenStore, dbConnected bool) http.Handler {
	return NewServerFromDeps(Deps{Users: repo, Tokens: tokens, DBConnected: dbConnected})
}

// NewServerWithAdmin also serves the ACCESS_ADMIN staff administration API when admin is not nil.
func NewServerWithAdmin(repo UserStore, tokens TokenStore, admin AdminStore, dbConnected bool) http.Handler {
	return NewServerFromDeps(Deps{Users: repo, Tokens: tokens, Admin: admin, DBConnected: dbConnected})
}

// clientIP identifies the caller. The gateway removes any client-supplied X-Forwarded-For and appends the
// real peer address, so the LAST entry is trustworthy and earlier ones are not. Without the header
// (direct access) the peer address is used.
func clientIP(r *http.Request) string {
	if parts := strings.Split(r.Header.Get("X-Forwarded-For"), ","); len(parts) > 0 {
		for i := len(parts) - 1; i >= 0; i-- {
			if ip := strings.TrimSpace(parts[i]); ip != "" {
				return ip
			}
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// NewServerFromDeps builds the IAM HTTP handler.
func NewServerFromDeps(d Deps) http.Handler {
	repo, tokens, admin, dbConnected := d.Users, d.Tokens, d.Admin, d.DBConnected
	recorder := d.Audit
	if recorder == nil {
		recorder = audit.Noop{}
	}
	record := func(r *http.Request, name, outcome, userID string, detail map[string]any) {
		recorder.Record(r.Context(), audit.Event{
			Name: name, UserID: userID, IP: clientIP(r), UserAgent: r.UserAgent(), Outcome: outcome, Detail: detail,
		})
	}
	blocked := func(w http.ResponseWriter, r *http.Request, limiter ratelimit.Limiter, key, event, userID string) bool {
		if limiter == nil {
			return false
		}
		isBlocked, retryAfter, err := limiter.Blocked(r.Context(), key)
		if err != nil {
			dependency.WriteUnavailable(w, r, err)
			return true
		}
		if !isBlocked {
			return false
		}
		record(r, event, audit.OutcomeBlocked, userID, nil)
		seconds := int(retryAfter.Seconds()) + 1
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		response.Error(w, r, http.StatusTooManyRequests, "TOO_MANY_ATTEMPTS", "Too many failed attempts; try again later", nil)
		return true
	}
	blockedByLimiter := func(w http.ResponseWriter, r *http.Request, key, event, userID string) bool {
		return blocked(w, r, d.Limiter, key, event, userID)
	}
	blockedByAddressLimit := func(w http.ResponseWriter, r *http.Request, key string) bool {
		return blocked(w, r, d.SignInAddressLimit, key, audit.LoginBlocked, "")
	}
	recordFailure := func(r *http.Request, key string) {
		if d.Limiter != nil {
			_ = d.Limiter.RecordFailure(r.Context(), key)
		}
	}
	resetFailures := func(r *http.Request, key string) {
		if d.Limiter != nil {
			_ = d.Limiter.Reset(r.Context(), key)
		}
	}
	overLimit := func(w http.ResponseWriter, r *http.Request, limiter ratelimit.Limiter, key string) (bool, error) {
		if limiter == nil {
			return false, nil
		}
		allowed, err := limiter.Consume(r.Context(), key)
		if err != nil || allowed {
			return false, err
		}
		_, retryAfter, err := limiter.Blocked(r.Context(), key)
		if err != nil {
			return false, err
		}
		w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())+1))
		response.Error(w, r, http.StatusTooManyRequests, "TOO_MANY_ATTEMPTS", "Too many attempts; try again later", nil)
		return true, nil
	}
	mux := http.NewServeMux()

	mux.Handle("GET /metrics", telemetry.DefaultRegistry().Handler())

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		response.JSON(w, http.StatusOK, "iam-auth-service healthy", map[string]any{
			"service":        "iam-auth-service",
			"postgresSchema": "iam",
			"mongoColl":      "iam_audit_logs",
			"dbConnected":    dbConnected,
		}, nil)
	})

	mux.HandleFunc("POST /api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Email    string `json:"email"`
			Password string `json:"password"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		fieldErrors := map[string][]string{}
		if req.Email == "" {
			fieldErrors["email"] = []string{"Email is required"}
		}
		if req.Password == "" {
			fieldErrors["password"] = []string{"Password is required"}
		}
		if len(fieldErrors) != 0 {
			response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed", fieldErrors)
			return
		}
		email := normalizeEmail(req.Email)
		limiterKey := ratelimit.KeyFor("login", email, clientIP(r))
		addressKey := ratelimit.KeyFor("login-address", "", clientIP(r))
		if blockedByAddressLimit(w, r, addressKey) || blockedByLimiter(w, r, limiterKey, audit.LoginBlocked, "") {
			return
		}
		u, err := repo.Authenticate(r.Context(), email, req.Password)
		if dependency.IsUnavailable(err) {
			dependency.WriteUnavailable(w, r, err)
			return
		}
		if err != nil {
			recordFailure(r, limiterKey)
			if d.SignInAddressLimit != nil {
				_ = d.SignInAddressLimit.RecordFailure(r.Context(), addressKey)
			}
			knownID := ""
			if known, lookupErr := repo.FindByEmail(r.Context(), email); lookupErr == nil {
				knownID = known.ID
			}
			record(r, audit.LoginFailed, audit.OutcomeFailure, knownID, map[string]any{"email": audit.RedactEmail(email)})
			response.Error(w, r, http.StatusUnauthorized, "INVALID_CREDENTIALS", err.Error(), nil)
			return
		}
		if u.MustChangePassword {
			challengePasswordChange(w, r, u)
			resetFailures(r, limiterKey)
			return
		}
		if d.MFA.challenge(w, r, u) {
			resetFailures(r, limiterKey)
			return
		}
		profile, ok := issueSession(w, r, tokens, u)
		if !ok {
			return
		}
		resetFailures(r, limiterKey)
		record(r, audit.LoginSuccess, audit.OutcomeSuccess, u.ID, nil)
		response.JSON(w, http.StatusOK, "Signed in", profile, nil)
	})

	// P1-T03 (D-02): customers self-register with email + password; the role is always CUSTOMER.
	mux.HandleFunc("POST /api/v1/auth/register", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Email    string `json:"email"`
			Password string `json:"password"`
			FullName string `json:"fullName"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		email := normalizeEmail(req.Email)
		if fieldErrors := validateRegistration(email, req.Password, req.FullName); len(fieldErrors) != 0 {
			response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed", fieldErrors)
			return
		}
		limited, err := overLimit(w, r, d.RegisterLimit, ratelimit.KeyFor("register", "", clientIP(r)))
		if err != nil {
			dependency.WriteUnavailable(w, r, err)
			return
		}
		if limited {
			return
		}
		u, err := repo.Register(r.Context(), email, req.Password, strings.TrimSpace(req.FullName))
		if dependency.IsUnavailable(err) {
			dependency.WriteUnavailable(w, r, err)
			return
		}
		if errors.Is(err, repository.ErrEmailTaken) {
			response.Error(w, r, http.StatusConflict, "EMAIL_ALREADY_REGISTERED", "An account with this email already exists", nil)
			return
		}
		if err != nil {
			response.Error(w, r, http.StatusInternalServerError, "REGISTER_FAILED", "Could not create the account", nil)
			return
		}
		profile, ok := issueSession(w, r, tokens, u)
		if !ok {
			return
		}
		record(r, audit.Registered, audit.OutcomeSuccess, u.ID, nil)
		response.JSON(w, http.StatusCreated, "Account created", profile, nil)
	})

	// Refresh rotates the refresh token (D-03). Reusing an already-rotated token revokes the whole family.
	refresh := func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			RefreshToken string `json:"refreshToken"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		if req.RefreshToken == "" {
			response.Error(w, r, http.StatusUnauthorized, "INVALID_REFRESH_TOKEN", "Refresh token is invalid", nil)
			return
		}
		claims, err := auth.ParseRefreshToken(req.RefreshToken)
		if err != nil {
			response.Error(w, r, http.StatusUnauthorized, "INVALID_REFRESH_TOKEN", "Refresh token is invalid or expired", nil)
			return
		}
		limited, err := overLimit(w, r, d.RefreshLimit, ratelimit.KeyFor("refresh", claims.UserID, ""))
		if err != nil {
			log.Printf("[iam-auth-service] refresh limit unavailable, allowing the request: %v", err)
		}
		if limited {
			return
		}
		u, err := repo.FindByID(r.Context(), claims.UserID)
		if dependency.IsUnavailable(err) {
			dependency.WriteUnavailable(w, r, err)
			return
		}
		if err != nil || !u.IsActive || u.DeletedAt != nil {
			_ = tokens.RevokeFamilyOf(r.Context(), repository.HashToken(req.RefreshToken))
			response.Error(w, r, http.StatusUnauthorized, "USER_INACTIVE", "The account does not exist or is disabled", nil)
			return
		}
		if u.MustChangePassword {
			_ = tokens.RevokeFamilyOf(r.Context(), repository.HashToken(req.RefreshToken))
			response.Error(w, r, http.StatusUnauthorized, "PASSWORD_CHANGE_REQUIRED", "Sign in again to choose a new password", nil)
			return
		}
		if d.MFA != nil && d.MFA.Required && isStaff(u) {
			enrolled, err := d.MFA.enrolled(r.Context(), u.ID)
			if err != nil {
				writeMFAError(w, r, err)
				return
			}
			if !enrolled {
				_ = tokens.RevokeFamilyOf(r.Context(), repository.HashToken(req.RefreshToken))
				response.Error(w, r, http.StatusUnauthorized, "MFA_REQUIRED", "Sign in again to set up verification", nil)
				return
			}
		}
		nextID, err := repository.NewTokenID("rt-")
		if err != nil {
			response.Error(w, r, http.StatusInternalServerError, "TOKEN_SIGN_ERROR", "Could not create the refresh token", nil)
			return
		}
		nextToken, nextRec, err := signRefresh(u, nextID, "")
		if err != nil {
			response.Error(w, r, http.StatusInternalServerError, "TOKEN_SIGN_ERROR", "Could not create the refresh token", nil)
			return
		}
		_, err = tokens.Rotate(r.Context(), repository.HashToken(req.RefreshToken), nextRec, repository.HashToken(nextToken))
		switch {
		case dependency.IsUnavailable(err):
			dependency.WriteUnavailable(w, r, err)
			return
		case errors.Is(err, repository.ErrRefreshReused):
			record(r, audit.RefreshReuseDetected, audit.OutcomeFailure, u.ID, nil)
			response.Error(w, r, http.StatusUnauthorized, "REFRESH_TOKEN_REUSED", "Refresh token was already used; sign in again", nil)
			return
		case errors.Is(err, repository.ErrRefreshExpired):
			response.Error(w, r, http.StatusUnauthorized, "REFRESH_TOKEN_EXPIRED", "Refresh token has expired; sign in again", nil)
			return
		case err != nil:
			response.Error(w, r, http.StatusUnauthorized, "INVALID_REFRESH_TOKEN", "Refresh token is invalid", nil)
			return
		}
		accessTok, err := auth.SignAccessToken(u.Identity())
		if err != nil {
			response.Error(w, r, http.StatusInternalServerError, "TOKEN_SIGN_ERROR", "Could not create the access token", nil)
			return
		}
		response.JSON(w, http.StatusOK, "Token refreshed", map[string]string{
			"accessToken":  accessTok,
			"refreshToken": nextToken,
		}, nil)
	}
	mux.HandleFunc("POST /api/v1/auth/refresh", refresh)
	// Deprecated alias kept for one phase: the frontend contract (docs/04 6.3) still calls POST /auth/refresh.
	mux.HandleFunc("POST /auth/refresh", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Deprecation", "true")
		refresh(w, r)
	})

	// Logout revokes the whole refresh-token family of the presented token. It is idempotent.
	mux.HandleFunc("POST /api/v1/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			RefreshToken string `json:"refreshToken"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		if req.RefreshToken == "" {
			response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed",
				map[string][]string{"refreshToken": {"Refresh token is required"}})
			return
		}
		if err := tokens.RevokeFamilyOf(r.Context(), repository.HashToken(req.RefreshToken)); err != nil {
			if dependency.IsUnavailable(err) {
				dependency.WriteUnavailable(w, r, err)
				return
			}
			response.Error(w, r, http.StatusInternalServerError, "LOGOUT_FAILED", "Could not sign out", nil)
			return
		}
		userID := ""
		if claims, err := auth.ParseRefreshToken(req.RefreshToken); err == nil {
			userID = claims.UserID
		}
		record(r, audit.Logout, audit.OutcomeSuccess, userID, nil)
		response.JSON(w, http.StatusOK, "Signed out", map[string]bool{"revoked": true}, nil)
	})

	profileOf := func(u repository.User) UserProfile {
		id := u.Identity()
		return UserProfile{
			ID:              u.ID,
			Name:            u.Name,
			Email:           u.Email,
			Phone:           u.Phone,
			Role:            u.Role,
			WarehouseScope:  u.WarehouseScope,
			Roles:           id.Roles,
			WarehouseScopes: id.WarehouseScopes,
		}
	}

	// writeLookupError answers for a failed user lookup of the authenticated subject.
	writeLookupError := func(w http.ResponseWriter, r *http.Request, err error) {
		if dependency.IsUnavailable(err) {
			dependency.WriteUnavailable(w, r, err)
			return
		}
		response.Error(w, r, http.StatusNotFound, "USER_NOT_FOUND", "The account does not exist", nil)
	}

	// GET /api/v1/auth/me: the signed-in user's profile with roles and warehouse scopes (I08).
	mux.Handle("GET /api/v1/auth/me", auth.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, _ := auth.ClaimsFrom(r.Context())
		u, err := repo.FindByID(r.Context(), claims.UserID)
		if err != nil {
			writeLookupError(w, r, err)
			return
		}
		if !u.IsActive || u.DeletedAt != nil {
			response.Error(w, r, http.StatusUnauthorized, "USER_INACTIVE", "The account does not exist or is disabled", nil)
			return
		}
		response.JSON(w, http.StatusOK, "Profile retrieved", profileOf(u), nil)
	})))

	// PATCH /api/v1/auth/me: the user may change only their own full name and phone number.
	mux.Handle("PATCH /api/v1/auth/me", auth.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, _ := auth.ClaimsFrom(r.Context())
		var req struct {
			FullName *string `json:"fullName"`
			Phone    *string `json:"phone"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		existing, err := repo.FindByID(r.Context(), claims.UserID)
		if err != nil {
			writeLookupError(w, r, err)
			return
		}
		if !existing.IsActive || existing.DeletedAt != nil {
			response.Error(w, r, http.StatusUnauthorized, "USER_INACTIVE", "The account does not exist or is disabled", nil)
			return
		}
		fieldErrors := map[string][]string{}
		update := repository.ProfileUpdate{}
		if req.FullName != nil {
			name := strings.TrimSpace(*req.FullName)
			if problems := validateName(name); len(problems) != 0 {
				fieldErrors["fullName"] = problems
			}
			update.FullName = &name
		}
		if req.Phone != nil {
			phone := normalizePhone(*req.Phone)
			if phone != "" && !validPhone(phone) {
				fieldErrors["phone"] = []string{"Phone must be an international number of 7 to 15 digits"}
			}
			update.Phone = &phone
		}
		if req.FullName == nil && req.Phone == nil {
			fieldErrors["fullName"] = []string{"Send at least one of fullName or phone"}
		}
		if len(fieldErrors) != 0 {
			response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed", fieldErrors)
			return
		}
		u, err := repo.UpdateProfile(r.Context(), claims.UserID, update)
		if err != nil {
			writeLookupError(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "Profile updated", profileOf(u), nil)
	})))

	// POST /api/v1/auth/change-password: needs the current password, signs every other session out and
	// returns a fresh session for this device.
	mux.Handle("POST /api/v1/auth/change-password", auth.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, _ := auth.ClaimsFrom(r.Context())
		var req struct {
			CurrentPassword string `json:"currentPassword"`
			NewPassword     string `json:"newPassword"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		u, err := repo.FindByID(r.Context(), claims.UserID)
		if err != nil {
			writeLookupError(w, r, err)
			return
		}
		if !u.IsActive || u.DeletedAt != nil {
			response.Error(w, r, http.StatusUnauthorized, "USER_INACTIVE", "The account does not exist or is disabled", nil)
			return
		}
		fieldErrors := map[string][]string{}
		if req.CurrentPassword == "" {
			fieldErrors["currentPassword"] = []string{"Current password is required"}
		}
		if problems := validatePassword(req.NewPassword, u.Email); len(problems) != 0 {
			fieldErrors["newPassword"] = problems
		} else if req.NewPassword == req.CurrentPassword {
			fieldErrors["newPassword"] = []string{"New password must differ from the current password"}
		}
		if len(fieldErrors) != 0 {
			response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed", fieldErrors)
			return
		}
		limiterKey := ratelimit.KeyFor("change-password", u.ID, clientIP(r))
		if blockedByLimiter(w, r, limiterKey, audit.PasswordChangeFailed, u.ID) {
			return
		}
		err = repo.ChangePassword(r.Context(), u.ID, req.CurrentPassword, req.NewPassword)
		switch {
		case dependency.IsUnavailable(err):
			dependency.WriteUnavailable(w, r, err)
			return
		case errors.Is(err, repository.ErrAccountDeleted):
			response.Error(w, r, http.StatusUnauthorized, "USER_INACTIVE", "The account does not exist or is disabled", nil)
			return
		case errors.Is(err, repository.ErrInvalidCredentials):
			recordFailure(r, limiterKey)
			record(r, audit.PasswordChangeFailed, audit.OutcomeFailure, u.ID, nil)
			response.Error(w, r, http.StatusForbidden, "INVALID_CURRENT_PASSWORD", "The current password is incorrect", nil)
			return
		case err != nil:
			response.Error(w, r, http.StatusInternalServerError, "CHANGE_PASSWORD_FAILED", "Could not change the password", nil)
			return
		}
		if err := tokens.RevokeAllForUser(r.Context(), u.ID); err != nil {
			if dependency.IsUnavailable(err) {
				dependency.WriteUnavailable(w, r, err)
				return
			}
			response.Error(w, r, http.StatusInternalServerError, "CHANGE_PASSWORD_FAILED", "Could not sign out other sessions", nil)
			return
		}
		record(r, audit.PasswordChanged, audit.OutcomeSuccess, u.ID, nil)
		changed, err := repo.FindByID(r.Context(), u.ID)
		if err != nil {
			writeLookupError(w, r, err)
			return
		}
		if d.MFA.challenge(w, r, changed) {
			resetFailures(r, limiterKey)
			return
		}
		profile, ok := issueSession(w, r, tokens, changed)
		if !ok {
			return
		}
		resetFailures(r, limiterKey)
		response.JSON(w, http.StatusOK, "Password changed; other sessions were signed out", profile, nil)
	})))

	mux.Handle("POST /api/v1/auth/delete-account", auth.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, _ := auth.ClaimsFrom(r.Context())
		var req struct {
			CurrentPassword string `json:"currentPassword"`
			Confirmation    string `json:"confirmation"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		fieldErrors := map[string][]string{}
		if req.CurrentPassword == "" {
			fieldErrors["currentPassword"] = []string{"Current password is required"}
		}
		if req.Confirmation != "DELETE" {
			fieldErrors["confirmation"] = []string{"Confirmation must be DELETE"}
		}
		if len(fieldErrors) != 0 {
			response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed", fieldErrors)
			return
		}
		limiterKey := ratelimit.KeyFor("delete-account", claims.UserID, clientIP(r))
		if blockedByLimiter(w, r, limiterKey, audit.AccountDeleteFailed, claims.UserID) {
			return
		}
		res, err := repo.DeleteAndAnonymize(r.Context(), claims.UserID, req.CurrentPassword)
		switch {
		case dependency.IsUnavailable(err):
			dependency.WriteUnavailable(w, r, err)
			return
		case errors.Is(err, repository.ErrStaffCannotSelfDelete):
			response.Error(w, r, http.StatusForbidden, "STAFF_ACCOUNT_CANNOT_SELF_DELETE", "Staff accounts cannot be self-deleted; contact an access administrator", nil)
			return
		case errors.Is(err, repository.ErrInvalidCredentials):
			recordFailure(r, limiterKey)
			record(r, audit.AccountDeleteFailed, audit.OutcomeFailure, claims.UserID, nil)
			response.Error(w, r, http.StatusForbidden, "INVALID_CURRENT_PASSWORD", "The current password is incorrect", nil)
			return
		case errors.Is(err, repository.ErrAccountDeleted), errors.Is(err, repository.ErrUserNotFound):
			response.Error(w, r, http.StatusUnauthorized, "USER_INACTIVE", "The account does not exist or is disabled", nil)
			return
		case err != nil:
			response.Error(w, r, http.StatusInternalServerError, "DELETE_ACCOUNT_FAILED", "Could not delete the account", nil)
			return
		}
		resetFailures(r, limiterKey)
		response.JSON(w, http.StatusOK, "Account deleted and personal data anonymized", map[string]any{
			"userId":         res.UserID,
			"anonymized":     true,
			"erasedAt":       res.ErasedAt.UTC().Format(time.RFC3339),
			"retentionUntil": res.RetentionUntil.UTC().Format(time.RFC3339),
		}, nil)
	})))

	registerInitialPasswordRoute(mux, repo)
	if d.MFA != nil {
		mfaHandlers{mfa: d.MFA, users: repo, tokens: tokens, limiter: d.Limiter, record: record}.register(mux)
	}
	if admin != nil {
		registerAdminRoutes(mux, admin)
		registerGrantRequestRoutes(mux, admin)
	}
	if d.AuditLog != nil {
		registerAuditRoutes(mux, d.AuditLog)
	}
	if d.Addresses != nil {
		registerAddressRoutes(mux, d.Addresses)
	}
	if d.Recovery != nil {
		d.Recovery.register(mux, overLimit, record)
	}
	if d.Staff != nil {
		registerContactRoutes(mux, d.Staff)
	}

	return middleware.Chain(mux)
}

// Config is the typed start-up configuration of the IAM service.
type Config struct {
	Port               string
	DatabaseURL        string
	RedisAddr          string
	RedisPass          string
	MFAKey             string
	PreviousMFAKey     string
	MFARequired        bool
	RegisterLimit      int
	SignInAddressLimit int
}

const minMFAKeyBytes = 32

const (
	defaultRegisterLimit = 20
	refreshLimit         = 60
)

func newLimiter(client *redis.Client, max int, window time.Duration) ratelimit.Limiter {
	if max == 0 {
		return nil
	}
	return ratelimit.NewRedis(client, max, window)
}

func mfaRequired(setting string, isDev bool) bool {
	if setting == "" {
		return !isDev
	}
	return setting != "false"
}

// loadConfig reads and validates the environment, including the mandatory JWT secrets.
// It also installs the secrets into pkg/auth. Every problem is reported in one error.
func loadConfig() (Config, error) {
	l := config.NewLoader()
	auth.LoadSecrets(l)
	internalauth.LoadToken(l)
	cfg := Config{
		Port:               l.Optional("IAM_AUTH_PORT", "8087"),
		DatabaseURL:        l.Optional("DATABASE_URL_IAM", "postgres://iam_svc_user:iam_secret@localhost:5432/commerce_lab?sslmode=disable&search_path=iam"),
		RedisAddr:          l.Optional("REDIS_ADDR", "localhost:6379"),
		RedisPass:          l.Optional("REDIS_PASSWORD", ""),
		MFAKey:             l.Secret("MFA_ENCRYPTION_KEY", minMFAKeyBytes),
		MFARequired:        mfaRequired(l.Optional("MFA_REQUIRED", ""), config.IsDev()),
		RegisterLimit:      l.Count("AUTH_REGISTER_LIMIT", defaultRegisterLimit),
		SignInAddressLimit: l.Count("AUTH_LOGIN_ADDRESS_LIMIT", 0),
	}
	if os.Getenv("MFA_ENCRYPTION_KEY_PREVIOUS") != "" {
		cfg.PreviousMFAKey = l.Secret("MFA_ENCRYPTION_KEY_PREVIOUS", minMFAKeyBytes)
	}
	return cfg, l.Err()
}

func main() {
	redact.InstallDefaultLogger()
	tracer := telemetry.Configure("iam-auth-service", os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"))
	defer func() { _ = tracer.Shutdown(context.Background()) }()
	cfg, err := loadConfig()
	if err != nil {
		log.Fatalf("[iam-auth-service] %v", err)
	}
	port, dbURL := cfg.Port, cfg.DatabaseURL
	ctx := context.Background()

	if len(os.Args) > 1 {
		if err := runCommand(ctx, cfg, os.Args[1:], os.Stdout); err != nil {
			log.Fatalf("[iam-auth-service] %v", err)
		}
		return
	}

	if migrate.EnabledOnStart() {
		if _, err := migrate.Up(ctx, dbURL, migrations.FS); err != nil {
			log.Fatalf("[iam-auth-service] migrations failed: %v", err)
		}
	}

	// IAM has no in-memory fallback: it never serves users that are not in Postgres,
	// so ALLOW_MEMORY_FALLBACK does not apply here.
	pool, err := db.ConnectPostgres(ctx, dbURL)
	if err != nil {
		log.Fatalf("[iam-auth-service] postgres is required and unavailable: %v", err)
	}
	defer pool.Close()
	httpserver.RequireReady("postgres", pool.Ping)

	if err := outbox.Start(ctx, "iam-auth-service", pool, outbox.IAMTable); err != nil {
		log.Fatalf("[iam-auth-service] %v", err)
	}

	// Sign-in rate limiting needs Redis; like Postgres it has no in-memory fallback.
	redisClient, err := db.ConnectRedis(ctx, cfg.RedisAddr, cfg.RedisPass)
	if err != nil {
		log.Fatalf("[iam-auth-service] redis is required and unavailable: %v", err)
	}
	defer func() { _ = redisClient.Close() }()
	httpserver.RequireReady("redis", func(ctx context.Context) error { return redisClient.Ping(ctx).Err() })

	repo := repository.NewUserRepository(pool)
	adminRepo := repository.NewAdminRepository(repo)
	if err := runAdminBootstrap(ctx, adminRepo); err != nil {
		log.Fatalf("[iam-auth-service] %v", err)
	}
	vault, err := mfa.NewVault(cfg.MFAKey, cfg.PreviousMFAKey)
	if err != nil {
		log.Fatalf("[iam-auth-service] %v", err)
	}
	mailer, err := mail.FromEnv(os.Getenv)
	if err != nil {
		log.Fatalf("[iam-auth-service] %v", err)
	}
	recovery := &Recovery{
		Store:        repo,
		AddressLimit: newLimiter(redisClient, cfg.RegisterLimit, ratelimit.Window),
		AccountLimit: newLimiter(redisClient, recoveryAccountLimit, ratelimit.Window),
		Background:   func(task func()) { go task() },
	}
	if mailer != nil {
		if recovery.WebURL, err = webURL(os.Getenv("PUBLIC_WEB_URL")); err != nil {
			log.Fatalf("[iam-auth-service] %v", err)
		}
		recovery.Mailer = mailer
	}
	handler := NewServerFromDeps(Deps{
		Recovery:           recovery,
		MFA:                &MFA{Store: repository.NewMFARepository(pool), Vault: vault, Required: cfg.MFARequired},
		Users:              repo,
		Tokens:             repository.NewRefreshRepository(repo),
		Admin:              adminRepo,
		Addresses:          repository.NewAddressRepository(pool),
		Staff:              repository.NewStaffDirectory(pool),
		Limiter:            ratelimit.NewRedis(redisClient, ratelimit.MaxFailures, ratelimit.Window),
		RegisterLimit:      newLimiter(redisClient, cfg.RegisterLimit, ratelimit.Window),
		SignInAddressLimit: newLimiter(redisClient, cfg.SignInAddressLimit, ratelimit.Window),
		RefreshLimit:       newLimiter(redisClient, refreshLimit, ratelimit.Window),
		Audit:              audit.NewPostgres(pool),
		AuditLog:           repository.NewAuditRepository(pool),
		DBConnected:        true,
	})
	log.Printf("[iam-auth-service] listening on :%s (schema: iam)", port)
	if err := httpserver.ListenAndServe(":"+port, handler); err != nil {
		log.Fatal(err)
	}
}
