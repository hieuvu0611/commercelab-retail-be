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
	category, code, title, body string
	mailed                      bool
	amountVnd                   int64
}

func (m message) metadata(orderID string) map[string]any {
	metadata := map[string]any{"orderId": orderID, "code": m.code}
	if m.amountVnd > 0 {
		metadata["amountVnd"] = m.amountVnd
	}
	return metadata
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
		Metadata: msg.metadata(orderID),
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
		msg := message{category: categoryOrder, code: "ORDER_RECEIVED", title: "Order received", body: order + " is received."}
		if owner.PaymentMethod == paymentPrepaid {
			msg.code = "ORDER_RECEIVED_PREPAID"
			msg.body += " Pay within 10 minutes to keep your items."
		}
		return msg, true
	case events.EventPaymentUnknown30m:
		return message{category: categoryPayment, code: "PAYMENT_CHECKING", title: "Payment being checked",
			body: "We are checking your payment for order " + orderID + " for up to 30 minutes. Do not pay again.", mailed: true}, true
	case events.EventOrderConfirmed:
		return message{category: categoryOrder, code: "ORDER_CONFIRMED", title: "Order confirmed", body: order + " is confirmed.", mailed: true}, true
	case events.EventOrderFailed:
		if e.Payload["failureCode"] == failureUnknownExpiry {
			return message{category: categoryOrder, code: "ORDER_CLOSED_UNVERIFIED", title: "Order closed",
				body: order + " was closed because payment could not be verified within 30 minutes.", mailed: true}, true
		}
		return message{category: categoryOrder, code: "ORDER_NOT_COMPLETED", title: "Order not completed", body: order + " was not completed.", mailed: true}, true
	case events.EventPaymentLateRefundNeed:
		refund := amount(e, "amountVnd")
		return message{category: categoryPayment, code: "LATE_REFUND_DUE", title: "Refund due",
			body: fmt.Sprintf("A late payment of %d VND for closed order %s will be returned to you.", refund, orderID), mailed: true, amountVnd: refund}, true
	case events.EventPaymentRefunded:
		refund := amount(e, "amountVnd")
		return message{category: categoryPayment, code: "REFUND_PAID", title: "Refund paid",
			body: fmt.Sprintf("%d VND was refunded for order %s.", refund, orderID), mailed: true, amountVnd: refund}, true
	case events.EventOrderCancelled:
		msg := message{category: categoryOrder, code: "ORDER_CANCELLED", title: "Order cancelled", body: order + " is cancelled.", mailed: true}
		if refund := amount(e, "refundAmountVnd"); refund > 0 {
			msg.code, msg.amountVnd = "ORDER_CANCELLED_REFUND_DUE", refund
			msg.body += fmt.Sprintf(" Refund due: %d VND.", refund)
		}
		return msg, true
	case events.EventOrderCancelRejected:
		return message{category: categoryOrder, code: "CANCEL_REJECTED", title: "Cancellation not possible", body: order + " was already handed to the carrier."}, true
	case events.EventShipmentHandedOver:
		return message{category: categoryShipment, code: "PARCEL_HANDED_OVER", title: "Parcel on its way", body: "A parcel of order " + orderID + " was handed to the carrier."}, true
	case events.EventShipmentDelivered:
		return message{category: categoryShipment, code: "PARCEL_DELIVERED", title: "Parcel delivered", body: "A parcel of order " + orderID + " was delivered.", mailed: true}, true
	case events.EventExceptionCaseOpened:
		if caseType := e.Payload["caseType"]; caseType == "DELIVERY_FAILED" || caseType == "PARTIAL_DELIVERY" {
			return message{category: categoryShipment, code: "DELIVERY_PROBLEM", title: "Delivery problem",
				body: "A parcel of order " + orderID + " could not be delivered in full. Support will follow up.", mailed: true}, true
		}
	}
	return message{}, false
}

func amount(e events.DomainEvent, key string) int64 {
	v, _ := e.Payload[key].(float64)
	return int64(v)
}
