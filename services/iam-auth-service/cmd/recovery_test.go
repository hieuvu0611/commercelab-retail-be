package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/mail"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/ratelimit"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/repository"
)

type fakeResets struct {
	email, token, password string
}

func (f *fakeResets) StartPasswordReset(_ context.Context, email string, _ time.Time) (repository.ResetRequest, error) {
	if email != f.email {
		return repository.ResetRequest{}, repository.ErrUserNotFound
	}
	return repository.ResetRequest{UserID: "user-1", Email: f.email, Token: f.token}, nil
}

func (f *fakeResets) PasswordResetAccount(_ context.Context, token string, _ time.Time) (string, string, error) {
	if token != f.token || f.password != "" {
		return "", "", repository.ErrResetTokenInvalid
	}
	return "user-1", f.email, nil
}

func (f *fakeResets) CompletePasswordReset(_ context.Context, _, newPassword string, _ time.Time) (string, error) {
	f.password = newPassword
	return "user-1", nil
}

type mailbox struct{ sent []mail.Message }

func (o *mailbox) Send(_ context.Context, m mail.Message) error {
	o.sent = append(o.sent, m)
	return nil
}

func recoveryServer(t *testing.T, sender mail.Sender, resets *fakeResets) http.Handler {
	t.Helper()
	return NewServerFromDeps(Deps{
		Users: newFakeStore(t), Tokens: newFakeTokens(), DBConnected: true,
		Recovery: &Recovery{
			Store: resets, Mailer: sender, WebURL: "https://shop.example",
			AddressLimit: ratelimit.NewMemory(10, 15*time.Minute, time.Now),
			AccountLimit: ratelimit.NewMemory(3, 15*time.Minute, time.Now),
			Background:   func(task func()) { task() },
		},
	})
}

func postRecovery(srv http.Handler, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Host = "attacker.example"
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestForgottenPasswordAnswersTheSameForEveryEmailAndMailsOnlyTheOwner(t *testing.T) {
	authtest.Configure(t)
	box := &mailbox{}
	srv := recoveryServer(t, box, &fakeResets{email: "lan@example.com", token: "tok-1"})

	known := postRecovery(srv, "/api/v1/auth/password/forgot", `{"email":" LAN@example.com "}`)
	unknown := postRecovery(srv, "/api/v1/auth/password/forgot", `{"email":"nobody@example.com"}`)
	if known.Code != http.StatusAccepted || unknown.Code != http.StatusAccepted || known.Body.Len() == 0 {
		t.Fatalf("%d %d", known.Code, unknown.Code)
	}
	if len(box.sent) != 1 || box.sent[0].To != "lan@example.com" || !strings.Contains(box.sent[0].Body, "https://shop.example/reset-password#token=tok-1") {
		t.Fatalf("mail: %+v", box.sent)
	}
	if strings.Contains(known.Body.String(), "tok-1") {
		t.Fatal("the token reached the response")
	}
	for range 5 {
		if rec := postRecovery(srv, "/api/v1/auth/password/forgot", `{"email":"lan@example.com"}`); rec.Code != http.StatusAccepted {
			t.Fatalf("repeat: %d", rec.Code)
		}
	}
	if len(box.sent) != 3 {
		t.Fatalf("one account got %d mails", len(box.sent))
	}
}

func TestResettingAPasswordChecksTheLinkAndThePolicy(t *testing.T) {
	authtest.Configure(t)
	resets := &fakeResets{email: "lan@example.com", token: "tok-1"}
	srv := recoveryServer(t, &mailbox{}, resets)
	reset := func(token, password string) *httptest.ResponseRecorder {
		return postRecovery(srv, "/api/v1/auth/password/reset", `{"token":"`+token+`","newPassword":"`+password+`"}`)
	}

	if rec := reset("wrong", "a-long-enough-password"); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "RESET_LINK_INVALID") {
		t.Fatalf("bad token: %d %s", rec.Code, rec.Body.String())
	}
	if rec := reset("tok-1", "short"); rec.Code != http.StatusUnprocessableEntity || resets.password != "" {
		t.Fatalf("weak password: %d %s", rec.Code, rec.Body.String())
	}
	if rec := reset("tok-1", "a-long-enough-password"); rec.Code != http.StatusOK || resets.password == "" {
		t.Fatalf("reset: %d %s", rec.Code, rec.Body.String())
	}
	if rec := reset("tok-1", "another-long-password"); rec.Code != http.StatusBadRequest {
		t.Fatalf("second use: %d", rec.Code)
	}
}

func TestRecoveryWithoutAMailServerIsUnavailableForEveryone(t *testing.T) {
	authtest.Configure(t)
	srv := recoveryServer(t, nil, &fakeResets{email: "lan@example.com"})

	for _, email := range []string{"lan@example.com", "nobody@example.com"} {
		rec := postRecovery(srv, "/api/v1/auth/password/forgot", `{"email":"`+email+`"}`)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "PASSWORD_RECOVERY_UNAVAILABLE") {
			t.Fatalf("%s: %d %s", email, rec.Code, rec.Body.String())
		}
	}
}
