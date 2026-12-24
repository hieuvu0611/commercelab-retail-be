package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/domain"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/stopalert"
)

type unreachableInbox struct{ domain.InboxStore }

func (unreachableInbox) ListInbox(context.Context, string) ([]domain.NotificationItem, error) {
	return nil, context.DeadlineExceeded
}
func (unreachableInbox) UnreadCount(context.Context, string) (int, error) {
	return 0, context.DeadlineExceeded
}
func (unreachableInbox) MarkAsRead(context.Context, string, string) (bool, error) {
	return false, context.DeadlineExceeded
}
func (unreachableInbox) MarkAllAsRead(context.Context, string) (int, error) {
	return 0, context.DeadlineExceeded
}

func TestAnUnreachableInboxIsReportedAndNotShownAsEmpty(t *testing.T) {
	authtest.Configure(t)
	srv := NewServer(domain.NewDispatcherWithStore(unreachableInbox{}), stopalert.NewHub(), defaultKeepAlive)
	token, err := auth.SignAccessToken(auth.Identity{UserID: "user-lan", Roles: []string{"CUSTOMER"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/notifications/user-lan"},
		{http.MethodPatch, "/api/v1/notifications/user-lan/NOTI-1/read"},
		{http.MethodPatch, "/api/v1/notifications/user-lan/read-all"},
	} {
		req := httptest.NewRequest(call.method, call.path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s: %d %s", call.method, call.path, rec.Code, rec.Body.String())
		}
	}
}
