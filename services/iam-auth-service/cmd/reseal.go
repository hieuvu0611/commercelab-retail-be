package main

import (
	"context"
	"fmt"
	"io"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/db"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/mfa"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/repository"
)

const resealCommand = "mfa-reseal"

func runCommand(ctx context.Context, cfg Config, args []string, out io.Writer) error {
	if len(args) != 1 || args[0] != resealCommand {
		return fmt.Errorf("unknown command %q; the only command is %s", args, resealCommand)
	}
	vault, err := mfa.NewVault(cfg.MFAKey, cfg.PreviousMFAKey)
	if err != nil {
		return err
	}
	pool, err := db.ConnectPostgres(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("postgres is required and unavailable: %w", err)
	}
	defer pool.Close()
	updated, err := repository.NewMFARepository(pool).Reseal(ctx, vault.Reseal)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "resealed %d MFA secret(s) with the current key\n", updated)
	return err
}
