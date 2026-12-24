package main

import (
	"context"
	"errors"
	"net/http"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/repository"
)

type StaffDirectory interface {
	ActiveUserIDsByRole(ctx context.Context, role string) ([]string, error)
	ActiveEmail(ctx context.Context, userID string) (string, error)
}

func registerContactRoutes(mux *http.ServeMux, staff StaffDirectory) {
	mux.Handle("GET /api/v1/users/internal/by-role/{role}", internalauth.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ids, err := staff.ActiveUserIDsByRole(r.Context(), r.PathValue("role"))
		if err != nil {
			dependency.WriteUnavailable(w, r, err)
			return
		}
		if ids == nil {
			ids = []string{}
		}
		response.JSON(w, http.StatusOK, "Active staff of the role", ids, nil)
	})))
	mux.Handle("GET /api/v1/users/internal/email/{id}", internalauth.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		email, err := staff.ActiveEmail(r.Context(), r.PathValue("id"))
		if errors.Is(err, repository.ErrUserNotFound) {
			response.Error(w, r, http.StatusNotFound, "USER_NOT_FOUND", "No active account with that id", nil)
			return
		}
		if err != nil {
			dependency.WriteUnavailable(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "Contact address", map[string]string{"email": email}, nil)
	})))
}
