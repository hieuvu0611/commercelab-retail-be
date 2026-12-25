package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/eventconsumer"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/domain"
	"github.com/hieuvu0611/commercelab-retail-be/services/inventory-warehouse-service/internal/repository"
)

type caseStates struct {
	status string
	err    error
}

func (c caseStates) Status(context.Context, string) (string, error) { return c.status, c.err }

func shortageEvent(caseType string, at time.Time) events.DomainEvent {
	return events.DomainEvent{EventID: "evt-" + caseType, EventType: events.EventExceptionCaseOpened, OccurredAt: at, Payload: map[string]any{
		"caseId": "CASE-SHP-1-" + caseType, "caseType": caseType, "orderId": "O-PICK", "warehouseId": "WH-HCM-01",
		"skuId": "SKU-BALO-BLACK-20L", "quantity": float64(2),
	}}
}

func blockedAfter(t *testing.T, cases caseStates, stream ...events.DomainEvent) (int64, error) {
	t.Helper()
	ctx := context.Background()
	repo := repository.NewInventoryRepository(nil)
	if _, err := repo.ReserveForOrder(ctx, "O-PICK", "WH-HCM-01", []domain.ReserveLine{{SkuID: "SKU-BALO-BLACK-20L", Quantity: 2}}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CommitOrderReservation(ctx, "O-PICK"); err != nil {
		t.Fatal(err)
	}
	handle := pickShortageHandler(repo, cases)
	var failed error
	for _, e := range stream {
		if err := handle(ctx, e); err != nil {
			failed = err
		}
	}
	st, _, err := repo.GetStock(ctx, "WH-HCM-01", "SKU-BALO-BLACK-20L")
	if err != nil {
		t.Fatal(err)
	}
	return st.Unsellable, failed
}

func TestOnlyAnOpenShortageRaisedSinceTheIntakeStartedBlocksStock(t *testing.T) {
	now := time.Now().Add(time.Second)
	fresh, history := shortageEvent("PICK_SHORTAGE", now), shortageEvent("PICK_SHORTAGE", now.Add(-time.Hour))
	incomplete := events.DomainEvent{EventID: "evt-bad", EventType: events.EventExceptionCaseOpened, OccurredAt: now, Payload: map[string]any{"caseType": "PICK_SHORTAGE"}}
	for name, tc := range map[string]struct {
		cases  caseStates
		stream []events.DomainEvent
		want   int64
	}{
		"open, delivered twice": {caseStates{status: "OPEN"}, []events.DomainEvent{fresh, fresh}, 2},
		"history":               {caseStates{status: "OPEN"}, []events.DomainEvent{history, history}, 0},
		"already resolved":      {caseStates{status: "CLOSED"}, []events.DomainEvent{fresh}, 0},
		"case unknown":          {caseStates{}, []events.DomainEvent{fresh}, 0},
		"other case types":      {caseStates{status: "OPEN"}, []events.DomainEvent{shortageEvent("DELIVERY_FAILED", now)}, 0},
	} {
		got, err := blockedAfter(t, tc.cases, tc.stream...)
		if err != nil || got != tc.want {
			t.Errorf("%s: blocked %d (want %d), err %v", name, got, tc.want, err)
		}
	}
	if got, err := blockedAfter(t, caseStates{status: "OPEN"}, incomplete); !eventconsumer.IsPermanent(err) || got != 0 {
		t.Fatalf("an incomplete shortage must be parked: blocked %d, err %v", got, err)
	}
	if got, err := blockedAfter(t, caseStates{err: errors.New("fulfillment is down")}, fresh); err == nil || got != 0 {
		t.Fatalf("a failed lookup must be retried: blocked %d, err %v", got, err)
	}
}

func TestCaseStatusComesFromFulfillment(t *testing.T) {
	if err := internalauth.Configure("internal-test-secret"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(internalauth.Reset)
	srv := httptest.NewServer(internalauth.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/internal/cases/CASE-1":
			_, _ = w.Write([]byte(`{"data":{"caseId":"CASE-1","status":"CLOSED"}}`))
		case "/api/v1/internal/cases/CASE-GONE":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"CASE_NOT_FOUND"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})))
	defer srv.Close()
	cases := newFulfillmentCases(srv.URL)

	if status, err := cases.Status(context.Background(), "CASE-1"); err != nil || status != "CLOSED" {
		t.Fatalf("status = %q, %v", status, err)
	}
	if status, err := cases.Status(context.Background(), "CASE-GONE"); err != nil || status != "" {
		t.Fatalf("unknown case = %q, %v", status, err)
	}
	if _, err := cases.Status(context.Background(), "CASE-NO-ROUTE"); err == nil {
		t.Fatal("a missing route must not drop the event")
	}
}
