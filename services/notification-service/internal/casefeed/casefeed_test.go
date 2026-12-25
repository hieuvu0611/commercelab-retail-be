package casefeed

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/eventconsumer"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/internalauth"
)

func caseEvent(payload map[string]any) events.DomainEvent {
	return events.DomainEvent{EventID: "evt-1", EventType: events.EventExceptionCaseOpened, Payload: payload}
}

func backoffice(t *testing.T, status *int, got *[]Case) *Backoffice {
	t.Helper()
	if err := internalauth.Configure("internal-test-secret"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(internalauth.Reset)
	srv := httptest.NewServer(internalauth.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var c Case
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/backoffice/exception-cases" || json.NewDecoder(r.Body).Decode(&c) != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		*got = append(*got, c)
		w.WriteHeader(*status)
	})))
	t.Cleanup(srv.Close)
	return NewBackoffice(srv.URL)
}

func TestEachSourceBecomesItsCase(t *testing.T) {
	status, got := http.StatusCreated, []Case{}
	feed := NewHandler(backoffice(t, &status, &got))
	ctx := context.Background()

	for _, step := range []struct {
		handle func(context.Context, events.DomainEvent) error
		event  events.DomainEvent
		want   Case
	}{
		{feed.Order, caseEvent(map[string]any{"orderId": "O-1", "reason": "PAYMENT_UNKNOWN_EXPIRED"}),
			Case{"CASE-O-1-PAYMENT_UNKNOWN_EXPIRED", "PAYMENT_UNKNOWN_EXPIRED", "O-1", "PAYMENT_UNKNOWN_EXPIRED for O-1: PAYMENT_UNKNOWN_EXPIRED"}},
		{feed.Order, caseEvent(map[string]any{"orderId": "O-2", "reason": "PAYMENT_AMOUNT_MISMATCH"}),
			Case{"CASE-O-2-PAYMENT_AMOUNT_MISMATCH", "PAYMENT_AMOUNT_MISMATCH", "O-2", "PAYMENT_AMOUNT_MISMATCH for O-2: PAYMENT_AMOUNT_MISMATCH"}},
		{feed.Shipment, caseEvent(map[string]any{"caseId": "CASE-S-PICK_SHORTAGE-SKU", "caseType": "PICK_SHORTAGE", "orderId": "O-3", "reason": "1 missing"}),
			Case{"CASE-S-PICK_SHORTAGE-SKU", "PICK_SHORTFALL", "O-3", "PICK_SHORTFALL for O-3: 1 missing"}},
		{feed.Shipment, caseEvent(map[string]any{"caseId": "CASE-S-DELIVERY_FAILED", "caseType": "DELIVERY_FAILED", "orderId": "O-4", "reason": "absent"}),
			Case{"CASE-S-DELIVERY_FAILED", "DELIVERY_FAILED", "O-4", "DELIVERY_FAILED for O-4: absent"}},
		{feed.Shipment, caseEvent(map[string]any{"caseId": "CASE-S-PARTIAL_DELIVERY", "caseType": "PARTIAL_DELIVERY", "orderId": "O-5", "reason": "1 of 2"}),
			Case{"CASE-S-PARTIAL_DELIVERY", "PARTIAL_DELIVERY", "O-5", "PARTIAL_DELIVERY for O-5: 1 of 2"}},
		{feed.Inventory, caseEvent(map[string]any{"caseId": "CASE-TRF-1", "caseType": "TRANSFER_DISCREPANCY", "referenceId": "TRF-1", "reason": "short"}),
			Case{"CASE-TRF-1", "TRANSFER_DISCREPANCY", "TRF-1", "TRANSFER_DISCREPANCY for TRF-1: short"}},
	} {
		before := len(got)
		if err := step.handle(ctx, step.event); err != nil {
			t.Fatal(err)
		}
		if len(got) != before+1 || got[before] != step.want {
			t.Fatalf("posted %+v, want %+v", got[before:], step.want)
		}
	}

	before := len(got)
	for _, ignored := range []events.DomainEvent{
		{EventID: "evt-2", EventType: events.EventOrderCreated, Payload: map[string]any{"orderId": "O-1"}},
		caseEvent(map[string]any{"orderId": "O-1", "reason": "SOMETHING_ELSE"}),
	} {
		handlers := []func(context.Context, events.DomainEvent) error{feed.Order, feed.Shipment}
		if ignored.EventType != events.EventExceptionCaseOpened {
			handlers = append(handlers, feed.Inventory)
		}
		for _, handle := range handlers {
			if err := handle(ctx, ignored); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(got) != before {
		t.Fatalf("ignored events posted %+v", got[before:])
	}
	if err := feed.Shipment(ctx, caseEvent(map[string]any{"caseType": "PICK_SHORTAGE"})); !eventconsumer.IsPermanent(err) || len(got) != before {
		t.Fatalf("an incomplete case event must be parked: %v", err)
	}
}

func TestOnlyAPermanentRejectionIsParked(t *testing.T) {
	status, got := 0, []Case{}
	feed := NewHandler(backoffice(t, &status, &got))
	event := caseEvent(map[string]any{"caseId": "CASE-TRF-1", "caseType": "TRANSFER_DISCREPANCY", "referenceId": "TRF-1", "reason": "short"})
	for code, parked := range map[int]bool{500: false, 401: false, 400: true, 422: true} {
		status = code
		if err := feed.Inventory(context.Background(), event); err == nil || eventconsumer.IsPermanent(err) != parked {
			t.Errorf("status %d: err = %v, want parked %v", code, err, parked)
		}
	}
}

func TestUnassignedCasesAreListedFromTheBackoffice(t *testing.T) {
	if err := internalauth.Configure("internal-test-secret"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(internalauth.Reset)
	srv := httptest.NewServer(internalauth.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("status") != "OPEN_UNASSIGNED" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"caseId":"CASE-1","isSlaOverdue":true}]}`))
	})))
	defer srv.Close()

	open, err := NewBackoffice(srv.URL).Unassigned(context.Background())
	if err != nil || len(open) != 1 || open[0] != (OpenCase{CaseID: "CASE-1", IsSLAOverdue: true}) {
		t.Fatalf("open = %+v, %v", open, err)
	}
}
