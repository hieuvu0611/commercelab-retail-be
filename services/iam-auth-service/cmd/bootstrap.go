package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/config"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/repository"
)

const (
	bootstrapAdminEmailEnv    = "BOOTSTRAP_ADMIN_EMAIL"
	bootstrapAdminPasswordEnv = "BOOTSTRAP_ADMIN_PASSWORD"
	bootstrapAdminName        = "Access Administrator"
	publishedDemoPassword     = "Dev-Passw0rd-2026"
)

type adminBootstrapper interface {
	EnsureBootstrapAdmin(ctx context.Context, email, fullName, plain string) (bool, error)
}

func bootstrapAdmin(ctx context.Context, store adminBootstrapper, email, plain string, isDev bool) (bool, error) {
	email = normalizeEmail(email)
	if email == "" && plain == "" {
		return false, nil
	}
	if email == "" || plain == "" {
		return false, fmt.Errorf("%s and %s must be set together", bootstrapAdminEmailEnv, bootstrapAdminPasswordEnv)
	}
	if !validEmail(email) {
		return false, fmt.Errorf("%s must be a valid email address", bootstrapAdminEmailEnv)
	}
	if problems := validatePassword(plain, email); len(problems) != 0 {
		return false, fmt.Errorf("%s: %s", bootstrapAdminPasswordEnv, strings.Join(problems, "; "))
	}
	if !isDev && plain == publishedDemoPassword {
		return false, errors.New(bootstrapAdminPasswordEnv + " must not be the published demo password")
	}
	return store.EnsureBootstrapAdmin(ctx, email, bootstrapAdminName, plain)
}

func runAdminBootstrap(ctx context.Context, store adminBootstrapper) error {
	l := config.NewLoader()
	created, err := bootstrapAdmin(ctx, store, l.Optional(bootstrapAdminEmailEnv, ""), l.Optional(bootstrapAdminPasswordEnv, ""), config.IsDev())
	if errors.Is(err, repository.ErrBootstrapEmailTaken) {
		log.Printf("[iam-auth-service] WARNING: no administrator was created: %v", err)
		return nil
	}
	if err != nil {
		return err
	}
	if created {
		log.Print("[iam-auth-service] bootstrap administrator created from environment")
	}
	return nil
}
