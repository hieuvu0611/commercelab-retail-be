package customer

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/domain"
	"github.com/hieuvu0611/commercelab-retail-be/services/notification-service/internal/peers"
)

const (
	maxEventAge = 24 * time.Hour

	categoryOrder    = "ORDER"
	categoryPayment  = "PAYMENT"
	categoryShipment = "SHIPMENT"

	channelCounter       = "POS"
	paymentPrepaid       = "PREPAID"
	failureUnknownExpiry = "PAYMENT_UNKNOWN_EXPIRED"
)

type Orders interface {
	Owner(ctx context.Context, orderID string) (peers.Owner, error)
}

type Inbox interface {
	Dispatch(ctx context.Context, n domain.NotificationItem) (domain.NotificationItem, bool, error)
}

type Mailbox interface {
	Enqueue(ctx context.Context, eventID, userID, subject, body string) error
}

type message struct {
	category, title, body string
	mailed                bool
}

type Handler struct {
	orders Orders
	inbox  Inbox
	mail   Mailbox
}

func NewHandler(orders Orders, inbox Inbox) *Handler { return &Handler{orders: orders, inbox: inbox} }

func (h *Handler) WithMail(mail Mailbox) *Handler {
	h.mail = mail
	return h
}

func (h *Handler) Handle(ctx context.Context, e events.DomainEvent) error {
	orderID, _ := e.Payload["orderId"].(string)
	if orderID == "" || time.Since(e.OccurredAt) > maxEventAge {
		return nil
	}
	if _, ok := compose(e, orderID, peers.Owner{}); !ok {
		return nil
	}
	owner, err := h.orders.Owner(ctx, orderID)
	if errors.Is(err, peers.ErrNotFound) {
		log.Printf("[notification-service] skipping %s: order %s is unknown", e.EventID, orderID)
		return nil
	}
	if err != nil {
		return err
	}
	if owner.Channel == channelCounter {
		return nil
	}
	userID, _ := e.Payload["userId"].(string)
	if userID == "" {
		userID = owner.UserID
	}
	if userID == "" {
		return nil
	}
	msg, _ := compose(e, orderID, owner)
	_, _, err = h.inbox.Dispatch(ctx, domain.NotificationItem{
		EventID: e.EventID, RecipientID: userID, Category: msg.category, Title: msg.title, Message: msg.body,
		Metadata: map[string]any{"orderId": orderID},
	})
	if err != nil || h.mail == nil || !msg.mailed {
		return err
	}
	return h.mail.Enqueue(ctx, e.EventID, userID, msg.title, msg.body)
}

func compose(e events.DomainEvent, orderID string, owner peers.Owner) (message, bool) {
	order := "Order " + orderID
	switch e.EventType {
	case events.EventOrderCreated:
		body := order + " is received."
		if owner.PaymentMethod == paymentPrepaid {
			body += " Pay within 10 minutes to keep your items."
		}
		return message{categoryOrder, "Order received", body, false}, true
	case events.EventPaymentUnknown30m:
		return message{categoryPayment, "Payment being checked",
			"We are checking your payment for order " + orderID + " for up to 30 minutes. Do not pay again.", true}, true
	case events.EventOrderConfirmed:
		return message{categoryOrder, "Order confirmed", order + " is confirmed.", true}, true
	case events.EventOrderFailed:
		if e.Payload["failureCode"] == failureUnknownExpiry {
			return message{categoryOrder, "Order closed", order + " was closed because payment could not be verified within 30 minutes.", true}, true
		}
		return message{categoryOrder, "Order not completed", order + " was not completed.", true}, true
	case events.EventPaymentLateRefundNeed:
		return message{categoryPayment, "Refund due",
			fmt.Sprintf("A late payment of %d VND for closed order %s will be returned to you.", amount(e, "amountVnd"), orderID), true}, true
	case events.EventPaymentRefunded:
		return message{categoryPayment, "Refund paid", fmt.Sprintf("%d VND was refunded for order %s.", amount(e, "amountVnd"), orderID), true}, true
	case events.EventOrderCancelled:
		body := order + " is cancelled."
		if refund := amount(e, "refundAmountVnd"); refund > 0 {
			body += fmt.Sprintf(" Refund due: %d VND.", refund)
		}
		return message{categoryOrder, "Order cancelled", body, true}, true
	case events.EventOrderCancelRejected:
		return message{categoryOrder, "Cancellation not possible", order + " was already handed to the carrier.", false}, true
	case events.EventShipmentHandedOver:
		return message{categoryShipment, "Parcel on its way", "A parcel of order " + orderID + " was handed to the carrier.", false}, true
	case events.EventShipmentDelivered:
		return message{categoryShipment, "Parcel delivered", "A parcel of order " + orderID + " was delivered.", true}, true
	case events.EventExceptionCaseOpened:
		if caseType := e.Payload["caseType"]; caseType == "DELIVERY_FAILED" || caseType == "PARTIAL_DELIVERY" {
			return message{categoryShipment, "Delivery problem",
				"A parcel of order " + orderID + " could not be delivered in full. Support will follow up.", true}, true
		}
	}
	return message{}, false
}

func amount(e events.DomainEvent, key string) int64 {
	v, _ := e.Payload[key].(float64)
	return int64(v)
}
