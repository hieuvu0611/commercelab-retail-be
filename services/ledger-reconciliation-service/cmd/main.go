package main

import (
	"context"
	"log"
	"net/http"
	"os"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/config"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/db"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/eventconsumer"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/httpserver"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/middleware"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/migrate"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/outbox"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/redact"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/s3"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/telemetry"
	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/internal/consumer"
	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/internal/repository"
	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/migrations"
)

func NewServer(
	repo *repository.LedgerRepository,
	settleRepo *repository.SettlementRepository,
	caseRepo *repository.CaseRepository,
	s3Client *s3.Client,
	pgConnected bool,
) http.Handler {
	if caseRepo == nil {
		caseRepo = repository.NewCaseRepository(nil)
	}
	mux := http.NewServeMux()

	mux.Handle("GET /metrics", telemetry.DefaultRegistry().Handler())

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		bucket := ""
		if s3Client != nil {
			bucket = s3Client.Bucket
		}
		response.JSON(w, http.StatusOK, "ledger-reconciliation-service healthy", map[string]any{
			"service":        "ledger-reconciliation-service",
			"postgresSchema": "ledger",
			"s3Bucket":       bucket,
			"pgConnected":    pgConnected,
		}, nil)
	})

	// Register P10 Ledger, Settlement & Case APIs
	registerLedgerRoutes(mux, repo)
	registerSettlementRoutes(mux, settleRepo, repo, caseRepo)
	registerCaseRoutes(mux, caseRepo, repo, settleRepo)
	registerInternalCaseRoutes(mux, caseRepo)

	return middleware.Chain(mux)
}

func main() {
	redact.InstallDefaultLogger()
	tracer := telemetry.Configure("ledger-reconciliation-service", os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"))
	defer func() { _ = tracer.Shutdown(context.Background()) }()
	port := config.EnvOrDefault("LEDGER_RECONCILIATION_PORT", "8086")
	pgURL := config.EnvOrDefault("DATABASE_URL_LEDGER", config.EnvOrDefault("DATABASE_URL", "postgres://ledger_svc_user:ledger_secret@localhost:5432/commerce_lab?sslmode=disable&search_path=ledger"))
	secrets := config.NewLoader()
	auth.LoadSecrets(secrets)
	internalauth.LoadToken(secrets)
	if err := secrets.Err(); err != nil {
		log.Fatalf("[ledger-reconciliation-service] %v", err)
	}
	s3Client := s3.NewFromEnv()

	ctx := context.Background()

	if migrate.EnabledOnStart() {
		if _, err := migrate.Up(ctx, pgURL, migrations.FS); err != nil {
			log.Fatalf("[ledger-reconciliation-service] migrations failed: %v", err)
		}
	}

	pgPool, err := db.ConnectPostgres(ctx, pgURL)
	if err := dependency.CheckStartup("ledger-reconciliation-service", "postgres", err); err != nil {
		log.Printf("[ledger-reconciliation-service] postgres not available (%v); operating in-memory", err)
	}
	if pgPool != nil {
		defer pgPool.Close()
	}

	repo := repository.NewLedgerRepository(pgPool)
	settleRepo := repository.NewSettlementRepository(pgPool)
	caseRepo := repository.NewCaseRepository(pgPool)

	posConsumer := &consumer.POSHandler{Repo: repo}
	go func() {
		err := eventconsumer.Run(ctx, eventconsumer.Config{
			Brokers: config.EnvOrDefault("REDPANDA_BROKERS", "localhost:19092"),
			Group:   "ledger-reconciliation-service-pos",
			Topic:   outbox.TopicFor("Order"),
		}, posConsumer.Handle)
		if err != nil {
			log.Printf("[ledger-reconciliation-service] POS event consumer stopped: %v", err)
		}
	}()

	paymentConsumer := &consumer.PaymentHandler{Repo: repo}
	for group, aggregate := range map[string]string{
		"ledger-reconciliation-service-payments":         "Payment",
		"ledger-reconciliation-service-payment-backfill": "PaymentBackfill",
	} {
		go func() {
			err := eventconsumer.Run(ctx, eventconsumer.Config{
				Brokers: config.EnvOrDefault("REDPANDA_BROKERS", "localhost:19092"),
				Group:   group,
				Topic:   outbox.TopicFor(aggregate),
			}, paymentConsumer.Handle)
			if err != nil {
				log.Printf("[ledger-reconciliation-service] %s consumer stopped: %v", aggregate, err)
			}
		}()
	}

	server := NewServer(repo, settleRepo, caseRepo, s3Client, pgPool != nil)

	log.Printf("[ledger-reconciliation-service] listening on :%s (schema: ledger, S3 bucket: %s)", port, s3Client.Bucket)
	if err := httpserver.ListenAndServe(":"+port, server); err != nil {
		log.Fatal(err)
	}
}
