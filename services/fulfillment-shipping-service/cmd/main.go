package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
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
	"github.com/hieuvu0611/commercelab-retail-be/pkg/redact"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/svcclient"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/telemetry"
	"github.com/hieuvu0611/commercelab-retail-be/services/fulfillment-shipping-service/internal/intake"
	"github.com/hieuvu0611/commercelab-retail-be/services/fulfillment-shipping-service/internal/inventory"
	"github.com/hieuvu0611/commercelab-retail-be/services/fulfillment-shipping-service/internal/shipment"
	"github.com/hieuvu0611/commercelab-retail-be/services/fulfillment-shipping-service/internal/timeline"
	"github.com/hieuvu0611/commercelab-retail-be/services/fulfillment-shipping-service/migrations"
)

// minWebhookSecretBytes is the shortest carrier webhook signing secret accepted outside APP_ENV=dev.
const minWebhookSecretBytes = 32

// consumerGroup is the consumer group of this service on the order topic.
const consumerGroup = "fulfillment-shipping-service"

const maxDeliveryPromiseDays = 365

func parseDeliveryPromise(setting string) (time.Duration, error) {
	if setting == "" {
		return shipment.DefaultDeliveryPromise, nil
	}
	days, err := strconv.Atoi(setting)
	if err != nil || days < 1 || days > maxDeliveryPromiseDays {
		return 0, fmt.Errorf("DELIVERY_PROMISE_DAYS must be a whole number of days from 1 to %d", maxDeliveryPromiseDays)
	}
	return time.Duration(days) * 24 * time.Hour, nil
}

// StockHandover takes an order's stock out of its warehouse (implemented by inventory.Client). ReleaseCommitted
// gives it back instead, when the parcel is stopped for a cancellation; the two exclude each other (SC06).
type StockHandover interface {
	Handover(ctx context.Context, bearer, orderID, warehouseID string) error
	ReleaseCommitted(ctx context.Context, bearer, orderID, warehouseID string) error
}

// Deps are the collaborators of the HTTP handler.
type Deps struct {
	Shipments shipment.Store
	// Stock hands the order's stock over in inventory.
	Stock StockHandover
	// Timeline records and reads shipment histories (optional: nil means no history).
	Timeline timeline.Recorder
	// WebhookSecret signs carrier webhook bodies (HMAC-SHA256, hex, X-Signature); empty rejects every notice.
	WebhookSecret         string
	PreviousWebhookSecret string
	DeliveryPromise       time.Duration
	// Now is the clock (default: UTC wall clock).
	Now func() time.Time
}

func (d Deps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now().UTC()
}

// NewServer builds the HTTP handler of the fulfillment service.
func NewServer(d Deps) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", telemetry.DefaultRegistry().Handler())
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		response.JSON(w, http.StatusOK, "fulfillment-shipping-service healthy", map[string]any{
			"service":        "fulfillment-shipping-service",
			"postgresSchema": "fulfillment",
			"mongoColl":      "fulfillment_timelines",
		}, nil)
	})
	registerStaffRoutes(mux, d)
	registerInternalRoutes(mux, d)
	registerWebhookRoutes(mux, d)
	registerTrackingRoute(mux, d)
	return middleware.Chain(mux)
}

func main() {
	redact.InstallDefaultLogger()
	tracer := telemetry.Configure("fulfillment-shipping-service", os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"))
	defer func() { _ = tracer.Shutdown(context.Background()) }()
	port := config.EnvOrDefault("FULFILLMENT_SHIPPING_PORT", "8085")
	pgURL := config.EnvOrDefault("DATABASE_URL_FULFILLMENT", "postgres://fulfillment_svc_user:fulfillment_secret@localhost:5432/commerce_lab?sslmode=disable&search_path=fulfillment")

	secrets := config.NewLoader()
	auth.LoadSecrets(secrets)
	internalauth.LoadToken(secrets)
	webhookSecret := secrets.Secret("CARRIER_WEBHOOK_SECRET", minWebhookSecretBytes)
	previousWebhookSecret := ""
	if os.Getenv("CARRIER_WEBHOOK_SECRET_PREVIOUS") != "" {
		previousWebhookSecret = secrets.Secret("CARRIER_WEBHOOK_SECRET_PREVIOUS", minWebhookSecretBytes)
	}
	deliveryPromise, promiseErr := parseDeliveryPromise(secrets.Optional("DELIVERY_PROMISE_DAYS", ""))
	if err := errors.Join(secrets.Err(), promiseErr); err != nil {
		log.Fatalf("[fulfillment-shipping-service] %v", err)
	}

	ctx := context.Background()
	if migrate.EnabledOnStart() {
		if _, err := migrate.Up(ctx, pgURL, migrations.FS); err != nil {
			log.Fatalf("[fulfillment-shipping-service] migrations failed: %v", err)
		}
	}
	pool, pgErr := db.ConnectPostgres(ctx, pgURL)
	if err := dependency.CheckStartup("fulfillment-shipping-service", "postgres", pgErr); err != nil {
		log.Fatal(err)
	}
	var store shipment.Store = shipment.NewMemoryStore()
	if pool != nil {
		defer pool.Close()
		httpserver.RequireReady("postgres", pool.Ping)
		store = shipment.NewPostgresStore(pool)
		if err := outbox.Start(ctx, "fulfillment-shipping-service", pool, shipment.OutboxTable); err != nil {
			log.Fatalf("[fulfillment-shipping-service] %v", err)
		}
	}

	stock := inventory.NewClient(config.EnvOrDefault("INVENTORY_SERVICE_URL", "http://localhost:8082"), svcclient.New(svcclient.Config{MaxRetries: 2}))
	// Without MongoDB (ALLOW_MEMORY_FALLBACK=true, dev/test only) timelines are kept in memory.
	var timelines timeline.Recorder = timeline.NewMemory()
	mongoStore, _, mongoErr := db.ConnectMongo(ctx, config.EnvOrDefault("MONGO_URI", "mongodb://mongo_admin:mongo_password@localhost:27017/commerce_lab_doc?authSource=admin"),
		config.EnvOrDefault("MONGO_DATABASE", "commerce_lab_doc"))
	if err := dependency.CheckStartup("fulfillment-shipping-service", "mongodb", mongoErr); err != nil {
		log.Fatal(err)
	}
	if mongoStore != nil {
		defer func() { _ = mongoStore.Close(context.Background()) }()
		mongoTimelines, err := timeline.NewMongoStore(ctx, mongoStore)
		if err != nil {
			log.Fatalf("[fulfillment-shipping-service] timeline store: %v", err)
		}
		timelines = mongoTimelines
	}

	in := &intake.Intake{Store: store, Now: func() time.Time { return time.Now().UTC() }, Timeline: timelines, Promise: deliveryPromise}
	brokers := config.EnvOrDefault("REDPANDA_BROKERS", "localhost:19092")
	go func() {
		err := eventconsumer.Run(ctx, eventconsumer.Config{Brokers: brokers, Group: consumerGroup, Topic: outbox.TopicFor("Order")}, in.Handle)
		if err != nil {
			log.Printf("[fulfillment-shipping-service] order event consumer stopped: %v", err)
		}
	}()

	log.Printf("[fulfillment-shipping-service] listening on :%s (schema: fulfillment, brokers: %s)", port, brokers)
	if err := httpserver.ListenAndServe(":"+port, NewServer(Deps{
		Shipments: store, Stock: stock, Timeline: timelines, WebhookSecret: webhookSecret, PreviousWebhookSecret: previousWebhookSecret, DeliveryPromise: deliveryPromise,
	})); err != nil {
		log.Fatal(err)
	}
}
