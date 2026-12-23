//go:build integration

package repository

import (
	"context"
	"slices"
	"testing"
)

func TestStaffByRoleListsOnlyActiveHolders(t *testing.T) {
	repo, ctx := integrationRepo(t)
	staff := NewStaffDirectory(repo.pool)

	before, err := staff.ActiveUserIDsByRole(ctx, "OPS_MGR")
	if err != nil || len(before) == 0 {
		t.Fatalf("seeded operations managers = %v, %v", before, err)
	}
	holder := before[0]
	if _, err := repo.pool.Exec(ctx, `UPDATE users SET is_active = FALSE WHERE id = $1`, holder); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := repo.pool.Exec(context.Background(), `UPDATE users SET is_active = TRUE WHERE id = $1`, holder); err != nil {
			t.Error(err)
		}
	})
	after, err := staff.ActiveUserIDsByRole(ctx, "OPS_MGR")
	if err != nil || slices.Contains(after, holder) || len(after) != len(before)-1 {
		t.Fatalf("after deactivation = %v, %v", after, err)
	}
}
