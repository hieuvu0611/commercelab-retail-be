package main

import (
	"errors"
	"net/http"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/password"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/request"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/repository"
)

type passwordChallenge struct {
	PasswordChangeRequired bool   `json:"passwordChangeRequired"`
	ChallengeToken         string `json:"challengeToken"`
}

func challengePasswordChange(w http.ResponseWriter, r *http.Request, u repository.User) {
	token, err := auth.SignChallengeToken(u.ID, credentialFingerprint(u))
	if err != nil {
		response.Error(w, r, http.StatusInternalServerError, "TOKEN_SIGN_ERROR", "Could not start the password change", nil)
		return
	}
	response.JSON(w, http.StatusOK, "A new password is required", passwordChallenge{PasswordChangeRequired: true, ChallengeToken: token}, nil)
}

func registerInitialPasswordRoute(mux *http.ServeMux, users UserStore) {
	mux.HandleFunc("POST /api/v1/auth/password/initial", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ChallengeToken string `json:"challengeToken"`
			NewPassword    string `json:"newPassword"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		expired := func() {
			response.Error(w, r, http.StatusUnauthorized, "PASSWORD_CHALLENGE_EXPIRED", "Sign in again to continue", nil)
		}
		claims, err := auth.ParseChallengeToken(req.ChallengeToken)
		if err != nil {
			expired()
			return
		}
		u, err := users.FindByID(r.Context(), claims.UserID)
		if dependency.IsUnavailable(err) {
			dependency.WriteUnavailable(w, r, err)
			return
		}
		if err != nil || !u.MustChangePassword || !u.IsActive || u.DeletedAt != nil || claims.ID != credentialFingerprint(u) {
			expired()
			return
		}
		problems := validatePassword(req.NewPassword, u.Email)
		if len(problems) == 0 {
			if same, err := password.Verify(req.NewPassword, u.PasswordHash); err == nil && same {
				problems = []string{"New password must differ from the temporary password"}
			}
		}
		if len(problems) != 0 {
			response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed",
				map[string][]string{"newPassword": problems})
			return
		}
		err = users.ReplaceTemporaryPassword(r.Context(), u.ID, u.PasswordHash, req.NewPassword)
		switch {
		case dependency.IsUnavailable(err):
			dependency.WriteUnavailable(w, r, err)
		case errors.Is(err, repository.ErrTemporaryPasswordGone):
			expired()
		case err != nil:
			response.Error(w, r, http.StatusInternalServerError, "CHANGE_PASSWORD_FAILED", "Could not change the password", nil)
		default:
			response.JSON(w, http.StatusOK, "Password changed", map[string]bool{"changed": true}, nil)
		}
	})
}
