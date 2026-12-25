//go:build integration

package repository

import (
	"errors"
	"strings"
	"testing"
)

func TestMFARepositoryLifecycle(t *testing.T) {
	users, ctx := integrationRepo(t)
	store := NewMFARepository(users.pool)
	const userID = "staff-finance"
	t.Cleanup(func() { _, _ = users.pool.Exec(ctx, `DELETE FROM user_mfa WHERE user_id = $1`, userID) })

	if _, err := store.Get(ctx, userID); !errors.Is(err, ErrMFANotFound) {
		t.Fatalf("expected not found, got %v", err)
	}
	for _, step := range []struct {
		name string
		run  func() (bool, error)
		want bool
	}{
		{"save pending", func() (bool, error) { return store.SavePending(ctx, userID, "sealed-1") }, true},
		{"replace pending", func() (bool, error) { return store.SavePending(ctx, userID, "sealed-2") }, true},
		{"activate", func() (bool, error) { return store.Activate(ctx, userID, 100, []string{"hash-a"}) }, true},
		{"enabled secret is not replaced", func() (bool, error) { return store.SavePending(ctx, userID, "sealed-3") }, false},
		{"same step is a replay", func() (bool, error) { return store.AdvanceStep(ctx, userID, 100) }, false},
		{"next step", func() (bool, error) { return store.AdvanceStep(ctx, userID, 101) }, true},
		{"recovery code", func() (bool, error) { return store.ConsumeRecoveryCode(ctx, userID, "hash-a") }, true},
		{"recovery code twice", func() (bool, error) { return store.ConsumeRecoveryCode(ctx, userID, "hash-a") }, false},
	} {
		got, err := step.run()
		if err != nil || got != step.want {
			t.Fatalf("%s: got %v err %v", step.name, got, err)
		}
	}
	if err := NewAdminRepository(users).ResetMFA(ctx, "staff-admin", userID, "lost phone"); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if _, err := store.Get(ctx, userID); !errors.Is(err, ErrMFANotFound) {
		t.Fatalf("reset must remove the secret, got %v", err)
	}
}

func TestMFARepositoryReseal(t *testing.T) {
	users, ctx := integrationRepo(t)
	store := NewMFARepository(users.pool)
	if _, err := users.pool.Exec(ctx, `DELETE FROM user_mfa`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = users.pool.Exec(ctx, `DELETE FROM user_mfa`) })
	for userID, sealed := range map[string]string{"staff-finance": "old:a", "staff-admin": "new:b"} {
		if _, err := store.SavePending(ctx, userID, sealed); err != nil {
			t.Fatal(err)
		}
	}
	reseal := func(sealed, _ string) (string, bool, error) {
		if rest, found := strings.CutPrefix(sealed, "old:"); found {
			return "new:" + rest, true, nil
		}
		if strings.HasPrefix(sealed, "new:") {
			return sealed, false, nil
		}
		return "", false, errors.New("unreadable")
	}
	if updated, err := store.Reseal(ctx, reseal); err != nil || updated != 1 {
		t.Fatalf("reseal: %d %v", updated, err)
	}
	record, err := store.Get(ctx, "staff-finance")
	if err != nil || record.SealedSecret != "new:a" {
		t.Fatalf("stored secret: %q %v", record.SealedSecret, err)
	}
	if _, err := users.pool.Exec(ctx, `UPDATE user_mfa SET sealed_secret = 'garbage' WHERE user_id = 'staff-admin'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Reseal(ctx, reseal); err == nil {
		t.Fatal("an unreadable secret must fail the run")
	}
}
