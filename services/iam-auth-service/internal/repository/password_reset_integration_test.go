//go:build integration

package repository

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestAPasswordResetTokenWorksOnceAndOnlyWhileFresh(t *testing.T) {
	repo, ctx := integrationRepo(t)
	email := fmt.Sprintf("reset-%d@example.com", time.Now().UnixNano())
	created, err := repo.Register(ctx, email, "an-old-long-password", "Reset Check")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = repo.pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, created.ID) })
	now := time.Now()

	first, err := repo.StartPasswordReset(ctx, email, now)
	if err != nil {
		t.Fatal(err)
	}
	second, err := repo.StartPasswordReset(ctx, email, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CompletePasswordReset(ctx, first.Token, "a-new-long-password", now); !errors.Is(err, ErrResetTokenInvalid) {
		t.Fatalf("superseded token: %v", err)
	}
	if _, err := repo.CompletePasswordReset(ctx, second.Token, "a-new-long-password", now.Add(PasswordResetLifetime+time.Second)); !errors.Is(err, ErrResetTokenInvalid) {
		t.Fatalf("expired token: %v", err)
	}
	if id, err := repo.CompletePasswordReset(ctx, second.Token, "a-new-long-password", now); err != nil || id != created.ID {
		t.Fatalf("reset: %v %v", id, err)
	}
	if _, err := repo.CompletePasswordReset(ctx, second.Token, "another-long-password", now); !errors.Is(err, ErrResetTokenInvalid) {
		t.Fatalf("reused token: %v", err)
	}
	if _, err := repo.Authenticate(ctx, email, "a-new-long-password"); err != nil {
		t.Fatalf("new password: %v", err)
	}
	if _, err := repo.Authenticate(ctx, email, "an-old-long-password"); err == nil {
		t.Fatal("the old password still works")
	}
	if _, err := repo.StartPasswordReset(ctx, "nobody@example.com", now); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("unknown email: %v", err)
	}
}
