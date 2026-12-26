package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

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
	"github.com/hieuvu0611/commercelab-retail-be/pkg/period"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/redact"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/svcclient"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/telemetry"
	"github.com/hieuvu0611/commercelab-retail-be/services/payment-service/internal/attempt"
	"github.com/hieuvu0611/commercelab-retail-be/services/payment-service/internal/codsync"
	"github.com/hieuvu0611/commercelab-retail-be/services/payment-service/internal/domain"
	"github.com/hieuvu0611/commercelab-retail-be/services/payment-service/internal/orderclient"
	"github.com/hieuvu0611/commercelab-retail-be/services/payment-service/internal/possync"
	"github.com/hieuvu0611/commercelab-retail-be/services/payment-service/internal/refund"
	"github.com/hieuvu0611/commercelab-retail-be/services/payment-service/migrations"
)

// defaultRefundInterval is how often pending refunds are paid out (and retried after a provider failure).
const defaultRefundInterval = "3s"

// minWebhookSecretBytes is the shortest webhook signing secret accepted outside APP_ENV=dev.
const minWebhookSecretBytes = 32

// NewServer builds the payment service handler.
func NewServer(engine *domain.PaymentEngine, store attempt.Store, opts Options) http.Handler {
	mux := http.NewServeMux()

	mux.Handle("GET /metrics", telemetry.DefaultRegistry().Handler())

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		response.JSON(w, http.StatusOK, "payment-service healthy", map[string]any{
			"service":        "payment-service",
			"postgresSchema": "payments",
			"mongoColl":      "payment_raw_webhooks (TTL 90d)",
		}, nil)
	})

	// I03, SC08: reserve the refund ceiling persistently before paying out. Only other services may call it.
	mux.Handle("POST /api/v1/payments/{orderId}/refund-reservations", internalauth.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		orderID := r.PathValue("orderId")
		var req struct {
			AmountVND   int64  `json:"amountVnd"`
			ReferenceID string `json:"referenceId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			response.Error(w, r, http.StatusBadRequest, "INVALID_PAYLOAD", "The refund amount is invalid", nil)
			return
		}
		if rs, ok := store.(attempt.ReservationStore); ok {
			sum, err := rs.ReserveRefund(r.Context(), orderID, strings.TrimSpace(req.ReferenceID), req.AmountVND)
			if err == nil {
				response.JSON(w, http.StatusCreated, "Refund ceiling reserved (I03)", sum, nil)
				return
			}
			if !errors.Is(err, attempt.ErrNotFound) {
				if errors.Is(err, attempt.ErrRefundCeiling) || errors.Is(err, attempt.ErrIdempotencyConflict) {
					response.Error(w, r, http.StatusConflict, "REFUND_CEILING_EXCEEDED", err.Error(), nil)
					return
				}
				writeStoreError(w, r, err)
				return
			}
		}
		summary, err := engine.ReserveRefundCeiling(orderID, req.AmountVND)
		if err != nil {
			response.Error(w, r, http.StatusConflict, "REFUND_CEILING_EXCEEDED", err.Error(), nil)
			return
		}
		response.JSON(w, http.StatusCreated, "Refund ceiling reserved (I03)", summary, nil)
	})))

	// Complete a reserved refund payout (refund_pending -> refunded_amount).
	mux.Handle("POST /api/v1/payments/{orderId}/refund-payouts", internalauth.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !opts.SimulatorEnabled && !opts.Local.Enabled {
			response.Error(w, r, http.StatusServiceUnavailable, "REFUND_PROVIDER_UNAVAILABLE", "No refund provider is configured; the refund stays pending", nil)
			return
		}
		orderID := r.PathValue("orderId")
		var req struct {
			AmountVND   int64  `json:"amountVnd"`
			ReferenceID string `json:"referenceId"`
			Reason      string `json:"reason"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			response.Error(w, r, http.StatusBadRequest, "INVALID_PAYLOAD", "The refund payout payload is invalid", nil)
			return
		}
		reason := cmp.Or(strings.TrimSpace(req.Reason), attempt.ReasonRMARefund)
		if reason != attempt.ReasonRMARefund && reason != attempt.ReasonExceptionRefund {
			response.Error(w, r, http.StatusBadRequest, "INVALID_PAYLOAD", "The refund reason is invalid", nil)
			return
		}
		providerRef := "SIM-RMA-" + orderID
		if ref := strings.TrimSpace(req.ReferenceID); ref != "" {
			providerRef = "SIM-" + ref
		}
		if rs, ok := store.(attempt.ReservationStore); ok {
			sum, err := rs.CompleteRefundReservation(r.Context(), orderID, strings.TrimSpace(req.ReferenceID), req.AmountVND, providerRef, reason)
			if err == nil {
				response.JSON(w, http.StatusOK, "Refund payout completed (I03)", sum, nil)
				return
			}
			if !errors.Is(err, attempt.ErrNotFound) {
				if errors.Is(err, attempt.ErrRefundCeiling) || errors.Is(err, attempt.ErrIdempotencyConflict) {
					response.Error(w, r, http.StatusConflict, "REFUND_CEILING_EXCEEDED", err.Error(), nil)
					return
				}
				writeStoreError(w, r, err)
				return
			}
		}
		summary, err := engine.CompleteRefund(orderID, req.AmountVND)
		if err != nil {
			response.Error(w, r, http.StatusConflict, "REFUND_CEILING_EXCEEDED", err.Error(), nil)
			return
		}
		response.JSON(w, http.StatusOK, "Refund payout completed (I03)", summary, nil)
	})))

	mux.Handle("GET /api/v1/payments/orders/{orderId}/summary", internalauth.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		orderID := r.PathValue("orderId")
		sum, err := store.Summary(r.Context(), orderID)
		if errors.Is(err, attempt.ErrNotFound) {
			response.Error(w, r, http.StatusNotFound, "PAYMENT_NOT_FOUND", "Payment summary not found", nil)
			return
		}
		if err != nil {
			writeStoreError(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "Payment summary", sum, nil)
	})))

	mux.Handle("GET /api/v1/payments/internal/metrics", internalauth.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ms, ok := store.(attempt.MetricsStore)
		if !ok {
			response.JSON(w, http.StatusOK, "Payment metrics", attempt.Totals{}, nil)
			return
		}
		totals, err := ms.Metrics(r.Context(), period.Since(r.URL.Query().Get("period"), time.Now()))
		if err != nil {
			writeStoreError(w, r, err)
			return
		}
		response.JSON(w, http.StatusOK, "Payment metrics", totals, nil)
	})))

	registerAttemptRoutes(mux, store, opts)
	return middleware.Chain(mux)
}

func main() {
	redact.InstallDefaultLogger()
	tracer := telemetry.Configure("payment-service", os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"))
	defer func() { _ = tracer.Shutdown(context.Background()) }()
	port := config.EnvOrDefault("PAYMENT_PORT", "8084")
	pgURL := config.EnvOrDefault("DATABASE_URL_PAYMENTS", "postgres://payment_svc_user:payment_secret@localhost:5432/commerce_lab?sslmode=disable&search_path=payments")

	secrets := config.NewLoader()
	auth.LoadSecrets(secrets)
	internalauth.LoadToken(secrets)
	webhookSecret := secrets.Secret("PAYMENT_WEBHOOK_SECRET", minWebhookSecretBytes)
	previousWebhookSecret := ""
	if os.Getenv("PAYMENT_WEBHOOK_SECRET_PREVIOUS") != "" {
		previousWebhookSecret = secrets.Secret("PAYMENT_WEBHOOK_SECRET_PREVIOUS", minWebhookSecretBytes)
	}
	if err := secrets.Err(); err != nil {
		log.Fatalf("[payment-service] %v", err)
	}
	// The outcome simulator is for development: on in APP_ENV=dev, otherwise only when asked for explicitly.
	simulator := config.EnvOrDefault("PAYMENT_SIMULATOR_ENABLED", "") == "true" ||
		(config.IsDev() && config.EnvOrDefault("PAYMENT_SIMULATOR_ENABLED", "") != "false")

	local, err := loadLocalPayment(os.Getenv)
	if err != nil {
		log.Fatalf("[payment-service] %v", err)
	}
	if err := requireSandbox(os.Getenv(config.AppEnvVar), simulator, local.Enabled,
		os.Getenv(config.SimulatedPaymentsSwitch) == "true"); err != nil {
		log.Fatalf("[payment-service] %v", err)
	}

	ctx := context.Background()
	if migrate.EnabledOnStart() {
		if _, err := migrate.Up(ctx, pgURL, migrations.FS); err != nil {
			log.Fatalf("[payment-service] migrations failed: %v", err)
		}
	}
	pool, pgErr := db.ConnectPostgres(ctx, pgURL)
	if err := dependency.CheckStartup("payment-service", "postgres", pgErr); err != nil {
		log.Fatal(err)
	}
	var store attempt.Store = attempt.NewMemoryStore()
	if pool != nil {
		defer pool.Close()
		httpserver.RequireReady("postgres", pool.Ping)
		store = attempt.NewPostgresStore(pool)
	}

	if pool != nil {
		if err := outbox.Start(ctx, "payment-service", pool, outbox.PaymentsTable); err != nil {
			log.Fatalf("[payment-service] %v", err)
		}
	}
	registerPaymentSLOMetrics(telemetry.DefaultRegistry(), newPGXSLODB(pool))
	refundEvery, err := time.ParseDuration(config.EnvOrDefault("PAYMENT_REFUND_INTERVAL", defaultRefundInterval))
	if err != nil || refundEvery < 500*time.Millisecond {
		log.Fatalf("[payment-service] PAYMENT_REFUND_INTERVAL must be a duration of at least 500ms: %v", err)
	}
	if simulator || local.Enabled {
		go (&refund.Worker{Store: store, Provider: refund.NewSimulator()}).Run(ctx, refundEvery)
	}
	orders := orderclient.New(config.EnvOrDefault("ORDER_SERVICE_URL", "http://localhost:8083"), svcclient.New(svcclient.Config{MaxRetries: 2}))
	posHandler := &possync.Handler{Store: store}
	go func() {
		err := eventconsumer.Run(ctx, eventconsumer.Config{
			Brokers: config.EnvOrDefault("REDPANDA_BROKERS", "localhost:19092"),
			Group:   "payment-service-pos",
			Topic:   outbox.TopicFor("Order"),
		}, posHandler.Handle)
		if err != nil {
			log.Printf("[payment-service] counter sale consumer stopped: %v", err)
		}
	}()
	codHandler := &codsync.Handler{Store: store, Orders: orders}
	go func() {
		err := eventconsumer.Run(ctx, eventconsumer.Config{
			Brokers: config.EnvOrDefault("REDPANDA_BROKERS", "localhost:19092"),
			Group:   "payment-service-cod",
			Topic:   outbox.TopicFor("Shipment"),
		}, codHandler.Handle)
		if err != nil {
			log.Printf("[payment-service] shipment COD consumer stopped: %v", err)
		}
	}()
	log.Printf("[payment-service] listening on :%s (schema: payments, simulator: %v)", port, simulator)
	if err := httpserver.ListenAndServe(":"+port, NewServer(domain.NewPaymentEngine(), store, Options{SimulatorEnabled: simulator, Local: local, WebhookSecret: webhookSecret, PreviousWebhookSecret: previousWebhookSecret, Orders: orders})); err != nil {
		log.Fatal(err)
	}
}
