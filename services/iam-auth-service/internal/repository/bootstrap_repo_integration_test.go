//go:build integration

package repository

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestBootstrapAdminCreatesOnceAndNeverResetsThePassword(t *testing.T) {
	repo, ctx := integrationRepo(t)
	admin := NewAdminRepository(repo)
	email := fmt.Sprintf("root-%d@example.com", time.Now().UnixNano())

	created, err := admin.EnsureBootstrapAdmin(ctx, email, "Root", "first-strong-password")
	if err != nil || !created {
		t.Fatalf("first run must create the administrator: created=%v err=%v", created, err)
	}
	u, err := repo.Authenticate(ctx, email, "first-strong-password")
	if err != nil || len(u.Grants) != 1 || u.Grants[0].Role != "ACCESS_ADMIN" {
		t.Fatalf("unexpected administrator %+v: %v", u, err)
	}

	created, err = admin.EnsureBootstrapAdmin(ctx, email, "Root", "second-strong-password")
	if err != nil || created {
		t.Fatalf("second run must change nothing: created=%v err=%v", created, err)
	}
	if _, err := repo.Authenticate(ctx, email, "second-strong-password"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("the password must not be reset, got %v", err)
	}
}
