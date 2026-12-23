package main

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/request"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/repository"
)

// AdminStore is what staff administration needs (implemented by repository.AdminRepository).
type AdminStore interface {
	CreateStaff(ctx context.Context, in repository.CreateStaffInput) (repository.User, error)
	SetRoles(ctx context.Context, actorID, targetID string, grants []repository.RoleGrant, reason string) (repository.User, error)
	Deactivate(ctx context.Context, actorID, targetID, reason string) (repository.User, error)
	ListUsers(ctx context.Context, f repository.ListFilter) ([]repository.User, int, error)
	ResetMFA(ctx context.Context, actorID, targetID, reason string) error
	ListGrantRequests(ctx context.Context, status string) ([]repository.GrantRequest, error)
	DecideGrantRequest(ctx context.Context, actorID, requestID string, approve bool, note string) (repository.GrantRequest, error)
	ResetStaffPassword(ctx context.Context, actorID, targetID, newPassword, reason string, reactivate bool) (repository.User, error)
}

const (
	minReasonLength  = 3
	maxReasonLength  = 500
	defaultPageLimit = 25
	maxPageLimit     = 100
)

// grantJSON is a role grant on the wire.
type grantJSON struct {
	Role        string `json:"role"`
	WarehouseID string `json:"warehouseId,omitempty"`
}

// adminUserJSON is a user as the administration screens see it.
type adminUserJSON struct {
	ID       string      `json:"id"`
	Email    string      `json:"email"`
	FullName string      `json:"fullName"`
	Phone    string      `json:"phone,omitempty"`
	IsActive bool        `json:"isActive"`
	Roles    []grantJSON `json:"roles"`

	PendingRequestID string `json:"pendingRequestId,omitempty"`
}

func toAdminUser(u repository.User) adminUserJSON {
	return adminUserJSON{ID: u.ID, Email: u.Email, FullName: u.Name, Phone: u.Phone, IsActive: u.IsActive, Roles: fromGrants(u.Grants)}
}

func fromGrants(grants []repository.RoleGrant) []grantJSON {
	roles := make([]grantJSON, 0, len(grants))
	for _, g := range grants {
		roles = append(roles, grantJSON{Role: g.Role, WarehouseID: g.WarehouseID})
	}
	return roles
}

func toGrants(in []grantJSON) []repository.RoleGrant {
	grants := make([]repository.RoleGrant, 0, len(in))
	for _, g := range in {
		grants = append(grants, repository.RoleGrant{Role: strings.TrimSpace(g.Role), WarehouseID: strings.TrimSpace(g.WarehouseID)})
	}
	return grants
}

func validateReason(reason string) []string {
	n := utf8.RuneCountInString(strings.TrimSpace(reason))
	if n < minReasonLength || n > maxReasonLength {
		return []string{"Reason is required (3 to 500 characters)"}
	}
	return nil
}

// writeAdminError maps repository errors to HTTP answers.
func writeAdminError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case dependency.IsUnavailable(err):
		dependency.WriteUnavailable(w, r, err)
	case errors.Is(err, repository.ErrSelfModification):
		response.Error(w, r, http.StatusForbidden, "CANNOT_MODIFY_OWN_ACCESS", "Administrators cannot change their own access", nil)
	case errors.Is(err, repository.ErrUserNotFound):
		response.Error(w, r, http.StatusNotFound, "USER_NOT_FOUND", "The user does not exist", nil)
	case errors.Is(err, repository.ErrNotStaffAccount):
		response.Error(w, r, http.StatusConflict, "NOT_STAFF_ACCOUNT", "Only staff accounts can be changed this way", nil)
	case errors.Is(err, repository.ErrAccountDeleted):
		response.Error(w, r, http.StatusConflict, "ACCOUNT_DELETED", "The account has been deleted", nil)
	case errors.Is(err, repository.ErrAccountInactive):
		response.Error(w, r, http.StatusConflict, "ACCOUNT_INACTIVE", "The account is deactivated. Reactivate it instead", nil)
	case errors.Is(err, repository.ErrAccountActive):
		response.Error(w, r, http.StatusConflict, "ACCOUNT_ALREADY_ACTIVE", "The account is already active", nil)
	case errors.Is(err, repository.ErrEmailTaken):
		response.Error(w, r, http.StatusConflict, "EMAIL_ALREADY_REGISTERED", "An account with this email already exists", nil)
	case errors.Is(err, repository.ErrNoApprover):
		response.Error(w, r, http.StatusConflict, "NO_APPROVER_AVAILABLE",
			"Nobody else can approve this yet. Grant the access administrator or operations manager role first", nil)
	case errors.Is(err, repository.ErrRequestAlreadyPending):
		response.Error(w, r, http.StatusConflict, "REQUEST_ALREADY_PENDING", "A role request is already waiting for this user", nil)
	case errors.Is(err, repository.ErrRequestNotFound):
		response.Error(w, r, http.StatusNotFound, "REQUEST_NOT_FOUND", "The role request does not exist", nil)
	case errors.Is(err, repository.ErrRequestNotPending):
		response.Error(w, r, http.StatusConflict, "REQUEST_NOT_PENDING", "The role request is already closed", nil)
	case errors.Is(err, repository.ErrOwnRequest):
		response.Error(w, r, http.StatusForbidden, "CANNOT_APPROVE_OWN_REQUEST", "The requester and the affected user cannot decide this request", nil)
	case errors.Is(err, repository.ErrUnknownRole):
		response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed",
			map[string][]string{"roles": {"Unknown role"}})
	default:
		response.Error(w, r, http.StatusInternalServerError, "ADMIN_OPERATION_FAILED", "The operation could not be completed", nil)
	}
}

// registerAdminRoutes adds the ACCESS_ADMIN-only staff administration API (P1-T09, B09).
func registerAdminRoutes(mux *http.ServeMux, admin AdminStore) {
	adminOnly := func(h http.HandlerFunc) http.Handler {
		return auth.RequireAuth(auth.RequireRole("ACCESS_ADMIN")(h))
	}
	actorID := func(r *http.Request) string {
		claims, _ := auth.ClaimsFrom(r.Context())
		return claims.UserID
	}

	mux.Handle("GET /api/v1/admin/users", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		limit, offset := defaultPageLimit, 0
		if v := r.URL.Query().Get("limit"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > maxPageLimit {
				response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed",
					map[string][]string{"limit": {"Limit must be between 1 and 100"}})
				return
			}
			limit = n
		}
		if v := r.URL.Query().Get("offset"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed",
					map[string][]string{"offset": {"Offset must be zero or more"}})
				return
			}
			offset = n
		}
		users, total, err := admin.ListUsers(r.Context(), repository.ListFilter{
			StaffOnly: r.URL.Query().Get("staff") == "true", Limit: limit, Offset: offset,
		})
		if err != nil {
			writeAdminError(w, r, err)
			return
		}
		items := make([]adminUserJSON, 0, len(users))
		for _, u := range users {
			items = append(items, toAdminUser(u))
		}
		pageCount := (total + limit - 1) / limit
		response.JSON(w, http.StatusOK, "Users retrieved", items, &response.Metadata{
			Total: int64(total), Page: offset/limit + 1, PageCount: pageCount, Limit: limit,
		})
	}))

	mux.Handle("POST /api/v1/admin/users", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Email    string      `json:"email"`
			FullName string      `json:"fullName"`
			Password string      `json:"password"`
			Roles    []grantJSON `json:"roles"`
			Reason   string      `json:"reason"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		email := normalizeEmail(req.Email)
		fieldErrors := validateRegistration(email, req.Password, req.FullName)
		if problems := repository.ValidGrants(toGrants(req.Roles)); len(problems) != 0 {
			fieldErrors["roles"] = problems
		}
		if problems := validateReason(req.Reason); len(problems) != 0 {
			fieldErrors["reason"] = problems
		}
		if len(fieldErrors) != 0 {
			response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed", fieldErrors)
			return
		}
		u, err := admin.CreateStaff(r.Context(), repository.CreateStaffInput{
			ActorID: actorID(r), Email: email, FullName: strings.TrimSpace(req.FullName), Password: req.Password,
			Grants: toGrants(req.Roles), Reason: strings.TrimSpace(req.Reason),
		})
		var pending *repository.PendingApprovalError
		if err != nil && !errors.As(err, &pending) {
			writeAdminError(w, r, err)
			return
		}
		created := toAdminUser(u)
		if pending != nil {
			created.PendingRequestID = pending.RequestID
		}
		response.JSON(w, http.StatusCreated, "User created", created, nil)
	}))

	mux.Handle("POST /api/v1/admin/users/{id}/mfa/reset", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Reason string `json:"reason"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		if problems := validateReason(req.Reason); len(problems) != 0 {
			response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed",
				map[string][]string{"reason": problems})
			return
		}
		if err := admin.ResetMFA(r.Context(), actorID(r), r.PathValue("id"), strings.TrimSpace(req.Reason)); err != nil {
			writeAdminError(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "Verification reset", map[string]bool{"reset": true}, nil)
	}))

	setPassword := func(reactivate bool, done string) http.Handler {
		return adminOnly(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Password string `json:"password"`
				Reason   string `json:"reason"`
			}
			if !request.DecodeJSON(w, r, &req) {
				return
			}
			fieldErrors := map[string][]string{}
			if problems := validatePassword(req.Password, ""); len(problems) != 0 {
				fieldErrors["password"] = problems
			}
			if problems := validateReason(req.Reason); len(problems) != 0 {
				fieldErrors["reason"] = problems
			}
			if len(fieldErrors) != 0 {
				response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed", fieldErrors)
				return
			}
			u, err := admin.ResetStaffPassword(r.Context(), actorID(r), r.PathValue("id"), req.Password, strings.TrimSpace(req.Reason), reactivate)
			var pending *repository.PendingApprovalError
			if errors.As(err, &pending) {
				response.JSON(w, http.StatusAccepted, "Waiting for approval", map[string]string{"pendingRequestId": pending.RequestID}, nil)
				return
			}
			if err != nil {
				writeAdminError(w, r, err)
				return
			}
			response.JSON(w, http.StatusOK, done, toAdminUser(u), nil)
		})
	}
	mux.Handle("POST /api/v1/admin/users/{id}/password-reset", setPassword(false, "Password reset"))
	mux.Handle("POST /api/v1/admin/users/{id}/reactivate", setPassword(true, "Account reactivated"))

	mux.Handle("PUT /api/v1/admin/users/{id}/roles", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Roles  []grantJSON `json:"roles"`
			Reason string      `json:"reason"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		fieldErrors := map[string][]string{}
		if problems := repository.ValidGrants(toGrants(req.Roles)); len(problems) != 0 {
			fieldErrors["roles"] = problems
		}
		if problems := validateReason(req.Reason); len(problems) != 0 {
			fieldErrors["reason"] = problems
		}
		if len(fieldErrors) != 0 {
			response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed", fieldErrors)
			return
		}
		target := r.PathValue("id")
		if target == actorID(r) {
			writeAdminError(w, r, repository.ErrSelfModification)
			return
		}
		u, err := admin.SetRoles(r.Context(), actorID(r), target, toGrants(req.Roles), strings.TrimSpace(req.Reason))
		var pending *repository.PendingApprovalError
		if errors.As(err, &pending) {
			response.JSON(w, http.StatusAccepted, "Waiting for approval", map[string]string{"pendingRequestId": pending.RequestID}, nil)
			return
		}
		if err != nil {
			writeAdminError(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "Roles updated", toAdminUser(u), nil)
	}))

	mux.Handle("POST /api/v1/admin/users/{id}/deactivate", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Reason string `json:"reason"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		if problems := validateReason(req.Reason); len(problems) != 0 {
			response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed",
				map[string][]string{"reason": problems})
			return
		}
		target := r.PathValue("id")
		if target == actorID(r) {
			writeAdminError(w, r, repository.ErrSelfModification)
			return
		}
		u, err := admin.Deactivate(r.Context(), actorID(r), target, strings.TrimSpace(req.Reason))
		if err != nil {
			writeAdminError(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "User deactivated", toAdminUser(u), nil)
	}))
}
