package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/domain"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/stopalert"
)

type brokenStore struct{ domain.InboxStore }

func (brokenStore) InsertIdempotent(context.Context, domain.NotificationItem) (domain.NotificationItem, bool, error) {
	return domain.NotificationItem{}, false, errors.New("database is down")
}

func TestDispatchAnswers503WhenTheStoreFails(t *testing.T) {
	if err := internalauth.Configure(testInternalToken); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(domain.NewDispatcherWithStore(brokenStore{}), stopalert.NewHub(), defaultKeepAlive)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/notifications/dispatch", strings.NewReader(`{"eventId":"evt-1","recipientId":"user-lan"}`))
	req.Header.Set(internalauth.Header, testInternalToken)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("dispatch = %d %s", rec.Code, rec.Body.String())
	}
}
