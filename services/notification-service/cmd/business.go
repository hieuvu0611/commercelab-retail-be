package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/config"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/eventconsumer"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/mail"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/outbox"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/approvalfeed"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/casefeed"
	customernotice "github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/customer"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/domain"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/ordermail"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/peers"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/refundwatch"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/staffalert"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	refundCheckInterval = time.Minute
	mailInterval        = 5 * time.Second
)

func positiveDuration(name, fallback string) (time.Duration, error) {
	d, err := time.ParseDuration(config.EnvOrDefault(name, fallback))
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration such as %s", name, fallback)
	}
	return d, nil
}

func approvalAlertStart(ctx context.Context, pool *pgxpool.Pool) (time.Time, error) {
	if pool == nil {
		return time.Now(), nil
	}
	var startedAt time.Time
	err := pool.QueryRow(ctx, `SELECT started_at FROM notifications.approval_alert_start WHERE id = 1`).Scan(&startedAt)
	if err != nil {
		return time.Time{}, fmt.Errorf("read the start of approval alerts: %w", err)
	}
	return startedAt, nil
}

func startBusinessNotifications(ctx context.Context, brokers string, pool *pgxpool.Pool, dispatcher *domain.Dispatcher) error {
	alertEvery, err := positiveDuration("STAFF_ALERT_INTERVAL", "30s")
	if err != nil {
		return err
	}
	refundLimit, err := positiveDuration("REFUND_STUCK_AFTER", "24h")
	if err != nil {
		return err
	}
	lookups := peers.New(
		config.EnvOrDefault("ORDER_SERVICE_URL", "http://localhost:8083"),
		config.EnvOrDefault("IAM_SERVICE_URL", "http://localhost:8087"),
	)
	backofficeURL := config.EnvOrDefault("BACKOFFICE_SERVICE_URL", "http://localhost:8088")
	backoffice := casefeed.NewBackoffice(backofficeURL)
	alertSince, err := approvalAlertStart(ctx, pool)
	if err != nil {
		return err
	}

	var store refundwatch.Store = refundwatch.NewMemoryStore()
	if pool != nil {
		store = refundwatch.NewPostgresStore(pool)
	}
	refunds := refundwatch.New(store, backoffice, refundLimit, time.Now)
	cases := casefeed.NewHandler(backoffice)
	messages := customernotice.NewHandler(lookups, dispatcher)
	sender, err := mail.FromEnv(os.Getenv)
	if err != nil {
		return err
	}
	switch {
	case sender == nil || pool == nil:
		log.Print("[notification-service] order email is off: SMTP_ADDR is not set")
	default:
		queue := ordermail.New(pool, lookups, sender)
		messages.WithMail(queue)
		go queue.Run(ctx, mailInterval)
	}

	for _, consumer := range []struct {
		group, aggregate string
		handle           eventconsumer.Handler
	}{
		{"notification-cases-order", "Order", cases.Order},
		{"notification-cases-shipment", "Shipment", cases.Shipment},
		{"notification-cases-inventory", "Inventory", cases.Inventory},
		{"notification-customer-order", "Order", messages.Handle},
		{"notification-customer-payment", "Payment", messages.Handle},
		{"notification-customer-shipment", "Shipment", messages.Handle},
		{"notification-refunds-order", "Order", refunds.Handle},
		{"notification-refunds-payment", "Payment", refunds.Handle},
	} {
		go func() {
			err := eventconsumer.Run(ctx, eventconsumer.Config{Brokers: brokers, Group: consumer.group, Topic: outbox.TopicFor(consumer.aggregate)}, consumer.handle)
			if err != nil {
				log.Printf("[notification-service] consumer %s stopped: %v", consumer.group, err)
			}
		}()
	}

	alerter := staffalert.New(backoffice, lookups, dispatcher).WithApprovals(alertSince,
		approvalfeed.NewRefunds(backofficeURL),
		approvalfeed.NewAdjustments(config.EnvOrDefault("INVENTORY_SERVICE_URL", "http://localhost:8082")),
	)
	go alerter.Run(ctx, alertEvery)
	go refunds.Run(ctx, refundCheckInterval)
	return nil
}
