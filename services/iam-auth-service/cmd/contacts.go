package main

import (
	"context"
	"net/http"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
)

type StaffDirectory interface {
	ActiveUserIDsByRole(ctx context.Context, role string) ([]string, error)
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
}
