package customer

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/domain"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/peers"
)

type fakeOrders struct {
	owner peers.Owner
	err   error
}

func (f fakeOrders) Owner(context.Context, string) (peers.Owner, error) { return f.owner, f.err }

var (
	prepaid = peers.Owner{UserID: "user-lan", PaymentMethod: "PREPAID", Channel: "ONLINE"}
	cod     = peers.Owner{UserID: "user-lan", PaymentMethod: "COD", Channel: "ONLINE"}
)

func event(eventType string, payload map[string]any) events.DomainEvent {
	if payload == nil {
		payload = map[string]any{}
	}
	payload["orderId"] = "O-1"
	return events.DomainEvent{EventID: "evt-" + eventType, EventType: eventType, OccurredAt: time.Now(), Payload: payload}
}

func handled(t *testing.T, owner peers.Owner, e events.DomainEvent) []domain.NotificationItem {
	t.Helper()
	inbox := domain.NewDispatcher()
	h := NewHandler(fakeOrders{owner: owner}, inbox)
	for range 2 {
		if err := h.Handle(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	return listed(inbox, "user-lan")
}

func TestEveryCustomerMessage(t *testing.T) {
	for _, tc := range []struct {
		name     string
		owner    peers.Owner
		event    events.DomainEvent
		category string
		title    string
		message  string
		code     string
		amount   any
	}{
		{"prepaid order", prepaid, event(events.EventOrderCreated, nil), "ORDER", "Order received", "Order O-1 is received. Pay within 10 minutes to keep your items.", "ORDER_RECEIVED_PREPAID", nil},
		{"cod order", cod, event(events.EventOrderCreated, nil), "ORDER", "Order received", "Order O-1 is received.", "ORDER_RECEIVED", nil},
		{"unknown payment", prepaid, event(events.EventPaymentUnknown30m, nil), "PAYMENT", "Payment being checked", "We are checking your payment for order O-1 for up to 30 minutes. Do not pay again.", "PAYMENT_CHECKING", nil},
		{"confirmed", prepaid, event(events.EventOrderConfirmed, nil), "ORDER", "Order confirmed", "Order O-1 is confirmed.", "ORDER_CONFIRMED", nil},
		{"closed unverified", prepaid, event(events.EventOrderFailed, map[string]any{"failureCode": "PAYMENT_UNKNOWN_EXPIRED"}), "ORDER", "Order closed", "Order O-1 was closed because payment could not be verified within 30 minutes.", "ORDER_CLOSED_UNVERIFIED", nil},
		{"failed", prepaid, event(events.EventOrderFailed, map[string]any{"failureCode": "PAYMENT_FAILED"}), "ORDER", "Order not completed", "Order O-1 was not completed.", "ORDER_NOT_COMPLETED", nil},
		{"late refund", prepaid, event(events.EventPaymentLateRefundNeed, map[string]any{"amountVnd": float64(660000)}), "PAYMENT", "Refund due", "A late payment of 660000 VND for closed order O-1 will be returned to you.", "LATE_REFUND_DUE", int64(660000)},
		{"refunded", prepaid, event(events.EventPaymentRefunded, map[string]any{"amountVnd": float64(1500000)}), "PAYMENT", "Refund paid", "1500000 VND was refunded for order O-1.", "REFUND_PAID", int64(1500000)},
		{"cancelled with refund", prepaid, event(events.EventOrderCancelled, map[string]any{"refundAmountVnd": float64(660000)}), "ORDER", "Order cancelled", "Order O-1 is cancelled. Refund due: 660000 VND.", "ORDER_CANCELLED_REFUND_DUE", int64(660000)},
		{"cancelled unpaid", prepaid, event(events.EventOrderCancelled, map[string]any{"refundAmountVnd": float64(0)}), "ORDER", "Order cancelled", "Order O-1 is cancelled.", "ORDER_CANCELLED", nil},
		{"cancel refused", prepaid, event(events.EventOrderCancelRejected, nil), "ORDER", "Cancellation not possible", "Order O-1 was already handed to the carrier.", "CANCEL_REJECTED", nil},
		{"handed over", prepaid, event(events.EventShipmentHandedOver, nil), "SHIPMENT", "Parcel on its way", "A parcel of order O-1 was handed to the carrier.", "PARCEL_HANDED_OVER", nil},
		{"delivered", prepaid, event(events.EventShipmentDelivered, nil), "SHIPMENT", "Parcel delivered", "A parcel of order O-1 was delivered.", "PARCEL_DELIVERED", nil},
		{"delivery failed", prepaid, event(events.EventExceptionCaseOpened, map[string]any{"caseType": "DELIVERY_FAILED"}), "SHIPMENT", "Delivery problem", "A parcel of order O-1 could not be delivered in full. Support will follow up.", "DELIVERY_PROBLEM", nil},
		{"partial delivery", prepaid, event(events.EventExceptionCaseOpened, map[string]any{"caseType": "PARTIAL_DELIVERY"}), "SHIPMENT", "Delivery problem", "A parcel of order O-1 could not be delivered in full. Support will follow up.", "DELIVERY_PROBLEM", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := handled(t, tc.owner, tc.event)
			if len(items) != 1 {
				t.Fatalf("got %d items", len(items))
			}
			got := items[0]
			if got.Category != tc.category || got.Title != tc.title || got.Message != tc.message || got.Metadata["orderId"] != "O-1" || got.Metadata["code"] != tc.code || got.Metadata["amountVnd"] != tc.amount || got.Channel != "IN_APP" {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestEventsThatSendNothing(t *testing.T) {
	old := event(events.EventOrderConfirmed, nil)
	old.OccurredAt = time.Now().Add(-25 * time.Hour)
	pos := prepaid
	pos.Channel = "POS"
	for name, tc := range map[string]struct {
		owner peers.Owner
		event events.DomainEvent
	}{
		"counter sale":    {pos, event(events.EventOrderConfirmed, nil)},
		"old event":       {prepaid, old},
		"late capture":    {prepaid, event(events.EventPaymentCaptured, nil)},
		"payment case":    {prepaid, event(events.EventExceptionCaseOpened, map[string]any{"reason": "PAYMENT_AMOUNT_MISMATCH"})},
		"picking problem": {prepaid, event(events.EventExceptionCaseOpened, map[string]any{"caseType": "PICK_SHORTAGE"})},
	} {
		if items := handled(t, tc.owner, tc.event); len(items) != 0 {
			t.Errorf("%s sent %+v", name, items)
		}
	}
}

func TestLookupFailures(t *testing.T) {
	ctx := context.Background()
	inbox := domain.NewDispatcher()
	if err := NewHandler(fakeOrders{err: peers.ErrNotFound}, inbox).Handle(ctx, event(events.EventOrderConfirmed, nil)); err != nil {
		t.Fatalf("unknown order must be dropped, got %v", err)
	}
	if err := NewHandler(fakeOrders{err: errors.New("down")}, inbox).Handle(ctx, event(events.EventOrderConfirmed, nil)); err == nil {
		t.Fatal("a failed lookup must be retried")
	}
}

type mailbox struct{ subjects []string }

func (m *mailbox) Enqueue(_ context.Context, _, _, subject, _ string) error {
	m.subjects = append(m.subjects, subject)
	return nil
}

func TestOnlyImportantMessagesAreAlsoSentByEmail(t *testing.T) {
	box := &mailbox{}
	h := NewHandler(fakeOrders{owner: prepaid}, domain.NewDispatcher()).WithMail(box)
	for _, e := range []events.DomainEvent{
		event(events.EventOrderCreated, nil),
		event(events.EventPaymentUnknown30m, nil),
		event(events.EventOrderConfirmed, nil),
		event(events.EventOrderFailed, nil),
		event(events.EventPaymentLateRefundNeed, map[string]any{"amountVnd": 1.0}),
		event(events.EventPaymentRefunded, map[string]any{"amountVnd": 1.0}),
		event(events.EventOrderCancelled, nil),
		event(events.EventOrderCancelRejected, nil),
		event(events.EventShipmentHandedOver, nil),
		event(events.EventShipmentDelivered, nil),
		event(events.EventExceptionCaseOpened, map[string]any{"caseType": "DELIVERY_FAILED"}),
	} {
		if err := h.Handle(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"Payment being checked", "Order confirmed", "Order not completed", "Refund due", "Refund paid", "Order cancelled", "Parcel delivered", "Delivery problem"}
	if strings.Join(box.subjects, "|") != strings.Join(want, "|") {
		t.Fatalf("mailed %q", box.subjects)
	}
}
