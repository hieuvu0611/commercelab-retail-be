package main

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/request"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/repository"
)

var grantRequestStatuses = []string{
	repository.GrantRequestPending, repository.GrantRequestApproved, repository.GrantRequestRejected, repository.GrantRequestClosed,
}

type grantRequestJSON struct {
	RequestID     string      `json:"requestId"`
	Action        string      `json:"action"`
	TargetUserID  string      `json:"targetUserId"`
	TargetName    string      `json:"targetName"`
	TargetEmail   string      `json:"targetEmail"`
	Grants        []grantJSON `json:"grants"`
	Reason        string      `json:"reason"`
	MakerUserID   string      `json:"makerUserId"`
	MakerName     string      `json:"makerName"`
	CheckerUserID string      `json:"checkerUserId,omitempty"`
	DecisionNote  string      `json:"decisionNote,omitempty"`
	Status        string      `json:"status"`
	CreatedAt     time.Time   `json:"createdAt"`
	DecidedAt     *time.Time  `json:"decidedAt,omitempty"`
}

func toGrantRequestJSON(req repository.GrantRequest) grantRequestJSON {
	return grantRequestJSON{
		RequestID: req.ID, Action: req.Action, TargetUserID: req.TargetUserID, TargetName: req.TargetName, TargetEmail: req.TargetEmail,
		Grants: fromGrants(req.Grants), Reason: req.Reason, MakerUserID: req.MakerUserID, MakerName: req.MakerName,
		CheckerUserID: req.CheckerUserID, DecisionNote: req.DecisionNote, Status: req.Status,
		CreatedAt: req.CreatedAt, DecidedAt: req.DecidedAt,
	}
}

func registerGrantRequestRoutes(mux *http.ServeMux, admin AdminStore) {
	approversOnly := func(h http.HandlerFunc) http.Handler {
		return auth.RequireAuth(auth.RequireRole("ACCESS_ADMIN", "OPS_MGR")(h))
	}

	mux.Handle("GET /api/v1/admin/role-requests", approversOnly(func(w http.ResponseWriter, r *http.Request) {
		status := r.URL.Query().Get("status")
		if status == "" {
			status = repository.GrantRequestPending
		}
		if !slices.Contains(grantRequestStatuses, status) {
			response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed",
				map[string][]string{"status": {"Unknown status"}})
			return
		}
		requests, err := admin.ListGrantRequests(r.Context(), status)
		if err != nil {
			writeAdminError(w, r, err)
			return
		}
		items := make([]grantRequestJSON, 0, len(requests))
		for _, req := range requests {
			items = append(items, toGrantRequestJSON(req))
		}
		response.JSON(w, http.StatusOK, "Role requests retrieved", items, nil)
	}))

	mux.Handle("POST /api/v1/admin/role-requests/{id}/decide", approversOnly(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Action string `json:"action"`
			Note   string `json:"note"`
		}
		if !request.DecodeJSON(w, r, &req) {
			return
		}
		note := strings.TrimSpace(req.Note)
		fieldErrors := map[string][]string{}
		if req.Action != "APPROVE" && req.Action != "REJECT" {
			fieldErrors["action"] = []string{"Action must be APPROVE or REJECT"}
		}
		if len([]rune(note)) > maxReasonLength {
			fieldErrors["note"] = []string{"Note must be at most 500 characters"}
		}
		if len(fieldErrors) != 0 {
			response.Error(w, r, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "Request validation failed", fieldErrors)
			return
		}
		claims, _ := auth.ClaimsFrom(r.Context())
		decided, err := admin.DecideGrantRequest(r.Context(), claims.UserID, r.PathValue("id"), req.Action == "APPROVE", note)
		if err != nil {
			writeAdminError(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "Role request decided", toGrantRequestJSON(decided), nil)
	}))
}
