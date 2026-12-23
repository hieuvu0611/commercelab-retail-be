package main

import (
	"context"
	"log"
	"os"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/config"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/db"
	"github.com/hieuvu0611/commercelab-retail-be/services/iam-auth-service/internal/repository"
)

func main() {
	appEnv := os.Getenv(config.AppEnvVar)
	if !config.IsDev() && appEnv != "staging" {
		log.Fatalf("[seed-demo] demo accounts are allowed only with %s=dev or staging, got %q", config.AppEnvVar, appEnv)
	}
	demoPassword := os.Getenv("DEV_SEED_PASSWORD")
	if demoPassword == "" {
		log.Fatal("[seed-demo] DEV_SEED_PASSWORD is required")
	}
	dsn := config.EnvOrDefault("DATABASE_URL_IAM", "postgres://iam_svc_user:iam_secret@localhost:5432/commerce_lab?sslmode=disable&search_path=iam")

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	pool, err := db.ConnectPostgres(ctx, dsn)
	if err != nil {
		log.Fatalf("[seed-demo] postgres is required: %v", err)
	}
	defer pool.Close()

	admin := repository.NewAdminRepository(repository.NewUserRepository(pool))
	activated, err := admin.ActivateDemoUsers(ctx, demoPassword)
	if err != nil {
		log.Fatalf("[seed-demo] failed: %v", err)
	}
	log.Printf("[seed-demo] activated %d demo accounts", activated)
}
