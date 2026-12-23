package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/request"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/audit"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/mfa"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/ratelimit"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/repository"
)

type MFAStore interface {
	Get(ctx context.Context, userID string) (repository.MFARecord, error)
	SavePending(ctx context.Context, userID, sealedSecret string) (bool, error)
	Activate(ctx context.Context, userID string, step int64, recoveryHashes []string) (bool, error)
	AdvanceStep(ctx context.Context, userID string, step int64) (bool, error)
	ConsumeRecoveryCode(ctx context.Context, userID, hash string) (bool, error)
}

type MFA struct {
	Store    MFAStore
	Vault    *mfa.Vault
	Required bool
	Now      func() time.Time
}

type mfaChallenge struct {
	MFARequired    bool   `json:"mfaRequired"`
	MFAEnrolled    bool   `json:"mfaEnrolled"`
	ChallengeToken string `json:"challengeToken"`
}

func isStaff(u repository.User) bool {
	return slices.ContainsFunc(u.Identity().Roles, func(role string) bool { return role != "CUSTOMER" })
}

func (m *MFA) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *MFA) enrolled(ctx context.Context, userID string) (bool, error) {
	rec, err := m.Store.Get(ctx, userID)
	if errors.Is(err, repository.ErrMFANotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return rec.Enabled, nil
}

func (m *MFA) challenge(w http.ResponseWriter, r *http.Request, u repository.User) bool {
	if m == nil || !isStaff(u) {
		return false
	}
	enrolled, err := m.enrolled(r.Context(), u.ID)
	if err != nil {
		writeMFAError(w, r, err)
		return true
	}
	if !enrolled && !m.Required {
		return false
	}
	token, err := auth.SignChallengeToken(u.ID, credentialFingerprint(u))
	if err != nil {
		response.Error(w, r, http.StatusInternalServerError, "TOKEN_SIGN_ERROR", "Could not start verification", nil)
		return true
	}
	response.JSON(w, http.StatusOK, "Verification required", mfaChallenge{MFARequired: true, MFAEnrolled: enrolled, ChallengeToken: token}, nil)
	return true
}

func writeMFAError(w http.ResponseWriter, r *http.Request, err error) {
	if dependency.IsUnavailable(err) {
		dependency.WriteUnavailable(w, r, err)
		return
	}
	response.Error(w, r, http.StatusInternalServerError, "MFA_FAILED", "Verification could not be completed", nil)
}

func credentialFingerprint(u repository.User) string {
	sum := sha256.Sum256([]byte(u.PasswordHash))
	return hex.EncodeToString(sum[:16])
}

type mfaRequest struct {
	ChallengeToken string `json:"challengeToken"`
	Code           string `json:"code"`
	RecoveryCode   string `json:"recoveryCode"`
}

type mfaHandlers struct {
	mfa     *MFA
	users   UserStore
	tokens  TokenStore
	limiter ratelimit.Limiter
	record  func(r *http.Request, name, outcome, userID string, detail map[string]any)
}

func (h mfaHandlers) register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/auth/mfa/enroll", h.enroll)
	mux.HandleFunc("POST /api/v1/auth/mfa/activate", h.activate)
	mux.HandleFunc("POST /api/v1/auth/mfa/verify", h.verify)
}

func (h mfaHandlers) subject(w http.ResponseWriter, r *http.Request) (mfaRequest, repository.User, bool) {
	var req mfaRequest
	if !request.DecodeJSON(w, r, &req) {
		return req, repository.User{}, false
	}
	claims, err := auth.ParseChallengeToken(req.ChallengeToken)
	if err != nil {
		response.Error(w, r, http.StatusUnauthorized, "MFA_CHALLENGE_EXPIRED", "Sign in again to continue", nil)
		return req, repository.User{}, false
	}
	u, err := h.users.FindByID(r.Context(), claims.UserID)
	if dependency.IsUnavailable(err) {
		dependency.WriteUnavailable(w, r, err)
		return req, repository.User{}, false
	}
	if err != nil || !u.IsActive || u.DeletedAt != nil {
		response.Error(w, r, http.StatusUnauthorized, "USER_INACTIVE", "The account does not exist or is disabled", nil)
		return req, repository.User{}, false
	}
	if claims.ID != credentialFingerprint(u) {
		response.Error(w, r, http.StatusUnauthorized, "MFA_CHALLENGE_EXPIRED", "Sign in again to continue", nil)
		return req, repository.User{}, false
	}
	return req, u, true
}

func (h mfaHandlers) blocked(w http.ResponseWriter, r *http.Request, key string) bool {
	if h.limiter == nil {
		return false
	}
	allowed, err := h.limiter.Consume(r.Context(), key)
	if err != nil {
		dependency.WriteUnavailable(w, r, err)
		return true
	}
	if !allowed {
		response.Error(w, r, http.StatusTooManyRequests, "TOO_MANY_ATTEMPTS", "Too many failed attempts; try again later", nil)
	}
	return !allowed
}

func (h mfaHandlers) reject(w http.ResponseWriter, r *http.Request, userID string) {
	h.record(r, "MFA_FAILED", audit.OutcomeFailure, userID, nil)
	response.Error(w, r, http.StatusUnauthorized, "INVALID_MFA_CODE", "The code is not valid", nil)
}

func (h mfaHandlers) enroll(w http.ResponseWriter, r *http.Request) {
	_, u, ok := h.subject(w, r)
	if !ok {
		return
	}
	secret, uri, err := mfa.NewSecret(u.Email)
	if err != nil {
		writeMFAError(w, r, err)
		return
	}
	sealed, err := h.mfa.Vault.Seal(secret, u.ID)
	if err != nil {
		writeMFAError(w, r, err)
		return
	}
	saved, err := h.mfa.Store.SavePending(r.Context(), u.ID, sealed)
	if err != nil {
		writeMFAError(w, r, err)
		return
	}
	if !saved {
		response.Error(w, r, http.StatusConflict, "MFA_ALREADY_ENABLED", "Verification is already set up", nil)
		return
	}
	response.JSON(w, http.StatusOK, "Scan the code with your authenticator app", map[string]string{"secret": secret, "otpauthUri": uri}, nil)
}

func (h mfaHandlers) matchCode(ctx context.Context, userID, code string) (int64, bool, error) {
	rec, err := h.mfa.Store.Get(ctx, userID)
	if errors.Is(err, repository.ErrMFANotFound) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	secret, err := h.mfa.Vault.Open(rec.SealedSecret, userID)
	if err != nil {
		return 0, false, err
	}
	step, ok := mfa.MatchStep(secret, code, h.mfa.now())
	return step, ok, nil
}

func (h mfaHandlers) activate(w http.ResponseWriter, r *http.Request) {
	req, u, ok := h.subject(w, r)
	if !ok {
		return
	}
	key := ratelimit.KeyFor("mfa", u.ID, "")
	if h.blocked(w, r, key) {
		return
	}
	step, matched, err := h.matchCode(r.Context(), u.ID, req.Code)
	if err != nil {
		writeMFAError(w, r, err)
		return
	}
	if !matched {
		h.reject(w, r, u.ID)
		return
	}
	codes, hashes, err := mfa.NewRecoveryCodes()
	if err != nil {
		writeMFAError(w, r, err)
		return
	}
	activated, err := h.mfa.Store.Activate(r.Context(), u.ID, step, hashes)
	if err != nil {
		writeMFAError(w, r, err)
		return
	}
	if !activated {
		response.Error(w, r, http.StatusConflict, "MFA_ALREADY_ENABLED", "Verification is already set up", nil)
		return
	}
	if err := h.tokens.RevokeAllForUser(r.Context(), u.ID); err != nil {
		writeMFAError(w, r, err)
		return
	}
	if h.limiter != nil {
		_ = h.limiter.Reset(r.Context(), key)
	}
	h.record(r, "MFA_ENABLED", audit.OutcomeSuccess, u.ID, nil)
	response.JSON(w, http.StatusOK, "Verification is set up", map[string][]string{"recoveryCodes": codes}, nil)
}

func (h mfaHandlers) verify(w http.ResponseWriter, r *http.Request) {
	req, u, ok := h.subject(w, r)
	if !ok {
		return
	}
	key := ratelimit.KeyFor("mfa", u.ID, "")
	if h.blocked(w, r, key) {
		return
	}
	accepted, err := h.consume(r.Context(), u.ID, req)
	if err != nil {
		writeMFAError(w, r, err)
		return
	}
	if !accepted {
		h.reject(w, r, u.ID)
		return
	}
	profile, ok := issueSession(w, r, h.tokens, u)
	if !ok {
		return
	}
	if h.limiter != nil {
		_ = h.limiter.Reset(r.Context(), key)
	}
	h.record(r, audit.LoginSuccess, audit.OutcomeSuccess, u.ID, nil)
	response.JSON(w, http.StatusOK, "Signed in", profile, nil)
}

func (h mfaHandlers) consume(ctx context.Context, userID string, req mfaRequest) (bool, error) {
	if req.RecoveryCode != "" {
		return h.mfa.Store.ConsumeRecoveryCode(ctx, userID, mfa.HashRecoveryCode(req.RecoveryCode))
	}
	step, matched, err := h.matchCode(ctx, userID, req.Code)
	if err != nil || !matched {
		return false, err
	}
	return h.mfa.Store.AdvanceStep(ctx, userID, step)
}
