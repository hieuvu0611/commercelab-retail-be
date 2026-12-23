package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/eventconsumer"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/outbox"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/svcclient"
	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/repository"
)

const (
	pickShortageGroup    = "inventory-pick-shortage"
	pickShortageCaseType = "PICK_SHORTAGE"
	openCaseStatus       = "OPEN"
	caseNotFoundCode     = "CASE_NOT_FOUND"
)

type shortageCases interface {
	Status(ctx context.Context, caseID string) (string, error)
}

type fulfillmentCases struct {
	http    *svcclient.Client
	baseURL string
}

func newFulfillmentCases(baseURL string) *fulfillmentCases {
	return &fulfillmentCases{http: svcclient.New(svcclient.Config{}), baseURL: strings.TrimRight(baseURL, "/")}
}

func (c *fulfillmentCases) Status(ctx context.Context, caseID string) (string, error) {
	var found struct {
		Status string `json:"status"`
	}
	_, err := c.http.Do(ctx, http.MethodGet, c.baseURL+"/api/v1/internal/cases/"+url.PathEscape(caseID), svcclient.Options{Internal: true}, nil, &found)
	var apiErr *svcclient.APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound && apiErr.Code == caseNotFoundCode {
		return "", nil
	}
	return found.Status, err
}

func pickShortageHandler(repo *repository.InventoryRepository, cases shortageCases) eventconsumer.Handler {
	return func(ctx context.Context, e events.DomainEvent) error {
		if e.EventType != events.EventExceptionCaseOpened || e.Payload["caseType"] != pickShortageCaseType {
			return nil
		}
		caseID, _ := e.Payload["caseId"].(string)
		orderID, _ := e.Payload["orderId"].(string)
		warehouseID, _ := e.Payload["warehouseId"].(string)
		skuID, _ := e.Payload["skuId"].(string)
		quantity, _ := e.Payload["quantity"].(float64)
		if caseID == "" || orderID == "" || warehouseID == "" || skuID == "" || int64(quantity) <= 0 {
			log.Printf("[inventory-warehouse-service] skipping %s: incomplete picking shortage", e.EventID)
			return nil
		}
		since, err := repo.PickShortageIntakeSince(ctx)
		if err != nil {
			return err
		}
		if e.OccurredAt.Before(since) {
			return nil
		}
		status, err := cases.Status(ctx, caseID)
		if err != nil {
			return err
		}
		if status != openCaseStatus {
			return nil
		}
		return repo.RecordPickShortage(ctx, caseID, orderID, warehouseID, skuID, int64(quantity))
	}
}

func startPickShortageConsumer(ctx context.Context, brokers string, repo *repository.InventoryRepository, cases shortageCases) {
	go func() {
		err := eventconsumer.Run(ctx, eventconsumer.Config{Brokers: brokers, Group: pickShortageGroup, Topic: outbox.TopicFor("Shipment")}, pickShortageHandler(repo, cases))
		if err != nil {
			log.Printf("[inventory-warehouse-service] picking shortage consumer stopped: %v", err)
		}
	}()
}
