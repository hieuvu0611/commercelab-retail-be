package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/mail"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/ratelimit"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/request"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/audit"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/repository"
)

const (
	recoveryAccountLimit = 3
	recoverySendTimeout  = 30 * time.Second
)

type ResetStore interface {
	StartPasswordReset(ctx context.Context, email string, now time.Time) (repository.ResetRequest, error)
	PasswordResetAccount(ctx context.Context, token string, now time.Time) (userID, email string, err error)
	CompletePasswordReset(ctx context.Context, token, newPassword string, now time.Time) (string, error)
}

type Recovery struct {
	Store        ResetStore
	Mailer       mail.Sender
	WebURL       string
	AddressLimit ratelimit.Limiter
	AccountLimit ratelimit.Limiter
	Background   func(task func())
}

func webURL(value string) (string, error) {
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", fmt.Errorf("PUBLIC_WEB_URL must be the address of the shop, such as https://shop.example")
	}
	return strings.TrimRight(value, "/"), nil
}

type overLimitFunc func(w http.ResponseWriter, r *http.Request, limiter ratelimit.Limiter, key string) (bool, error)

type recordFunc func(r *http.Request, name, outcome, userID string, detail map[string]any)

func (h *Recovery) register(mux *http.ServeMux, overLimit overLimitFunc, record recordFunc) {
	mux.HandleFunc("POST /api/v1/auth/password/forgot", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Email string `json:"email"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		if h.Mailer == nil {
			response.Error(w, r, http.StatusServiceUnavailable, "PASSWORD_RECOVERY_UNAVAILABLE", "Password recovery by email is not set up", nil)
			return
		}
		email := repository.NormalizeEmail(req.Email)
		if !validEmail(email) {
			response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed",
				map[string][]string{"email": {"Enter a valid email address"}})
			return
		}
		limited, err := overLimit(w, r, h.AddressLimit, ratelimit.KeyFor("recovery-address", "", clientIP(r)))
		if err != nil {
			dependency.WriteUnavailable(w, r, err)
			return
		}
		if limited {
			return
		}
		allowed := true
		if h.AccountLimit != nil {
			if allowed, err = h.AccountLimit.Consume(r.Context(), ratelimit.KeyFor("recovery", email, "")); err != nil {
				dependency.WriteUnavailable(w, r, err)
				return
			}
		}
		if allowed {
			ctx := context.WithoutCancel(r.Context())
			detached := r.Clone(ctx)
			h.Background(func() {
				sendCtx, cancel := context.WithTimeout(ctx, recoverySendTimeout)
				defer cancel()
				h.send(sendCtx, detached, email, record)
			})
		}
		response.JSON(w, http.StatusAccepted, "If an account exists for that email, we sent a reset link", map[string]any{}, nil)
	})

	mux.HandleFunc("POST /api/v1/auth/password/reset", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Token       string `json:"token"`
			NewPassword string `json:"newPassword"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		_, email, err := h.Store.PasswordResetAccount(r.Context(), req.Token, time.Now())
		if err != nil {
			writeResetError(w, r, err)
			return
		}
		if problems := validatePassword(req.NewPassword, email); len(problems) > 0 {
			response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed",
				map[string][]string{"newPassword": problems})
			return
		}
		userID, err := h.Store.CompletePasswordReset(r.Context(), req.Token, req.NewPassword, time.Now())
		if err != nil {
			writeResetError(w, r, err)
			return
		}
		record(r, audit.PasswordResetCompleted, audit.OutcomeSuccess, userID, nil)
		response.JSON(w, http.StatusOK, "Your password was changed. Sign in with the new password", map[string]any{}, nil)
	})
}

func (h *Recovery) send(ctx context.Context, r *http.Request, email string, record recordFunc) {
	reset, err := h.Store.StartPasswordReset(ctx, email, time.Now())
	if errors.Is(err, repository.ErrUserNotFound) {
		return
	}
	if err != nil {
		log.Printf("[iam-auth-service] password reset could not be started: %v", err)
		return
	}
	outcome := audit.OutcomeSuccess
	if err := h.Mailer.Send(ctx, mail.Message{
		To:      reset.Email,
		Subject: "Reset your password",
		Body: fmt.Sprintf("Open this link within %d minutes to set a new password:\n\n%s/reset-password#token=%s\n\nIf you did not ask for this, ignore this message. Your password has not changed.",
			int(repository.PasswordResetLifetime.Minutes()), h.WebURL, reset.Token),
	}); err != nil {
		log.Printf("[iam-auth-service] password reset mail was not sent for user %s: %v", reset.UserID, err)
		outcome = audit.OutcomeFailure
	}
	record(r.WithContext(ctx), audit.PasswordResetRequested, outcome, reset.UserID, nil)
}

func writeResetError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, repository.ErrResetTokenInvalid):
		response.Error(w, r, http.StatusBadRequest, "RESET_LINK_INVALID", "This reset link is invalid or has expired", nil)
	case dependency.IsUnavailable(err):
		dependency.WriteUnavailable(w, r, err)
	default:
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error", nil)
	}
}
