package casefeed

import (
	"context"
	"errors"
	"fmt"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/eventconsumer"
)

var paymentReasons = map[string]bool{"PAYMENT_UNKNOWN_EXPIRED": true, "PAYMENT_AMOUNT_MISMATCH": true}

var shipmentCategories = map[string]string{
	"PICK_SHORTAGE":    "PICK_SHORTFALL",
	"DELIVERY_FAILED":  "DELIVERY_FAILED",
	"PARTIAL_DELIVERY": "PARTIAL_DELIVERY",
}

type Handler struct{ backoffice *Backoffice }

func NewHandler(backoffice *Backoffice) *Handler { return &Handler{backoffice: backoffice} }

func (h *Handler) Order(ctx context.Context, e events.DomainEvent) error {
	orderID, reason := text(e, "orderId"), text(e, "reason")
	if e.EventType != events.EventExceptionCaseOpened || !paymentReasons[reason] {
		return nil
	}
	return h.post(ctx, e, Case{CaseID: "CASE-" + orderID + "-" + reason, Category: reason, ReferenceID: orderID}, orderID != "", reason)
}

func (h *Handler) Shipment(ctx context.Context, e events.DomainEvent) error {
	category := shipmentCategories[text(e, "caseType")]
	if e.EventType != events.EventExceptionCaseOpened || category == "" {
		return nil
	}
	c := Case{CaseID: text(e, "caseId"), Category: category, ReferenceID: text(e, "orderId")}
	return h.post(ctx, e, c, c.CaseID != "" && c.ReferenceID != "", text(e, "reason"))
}

func (h *Handler) Inventory(ctx context.Context, e events.DomainEvent) error {
	if e.EventType != events.EventExceptionCaseOpened {
		return nil
	}
	c := Case{CaseID: text(e, "caseId"), Category: text(e, "caseType"), ReferenceID: text(e, "referenceId")}
	return h.post(ctx, e, c, c.CaseID != "" && c.Category != "" && c.ReferenceID != "", text(e, "reason"))
}

func (h *Handler) post(ctx context.Context, e events.DomainEvent, c Case, complete bool, reason string) error {
	if !complete {
		return eventconsumer.Permanent(errors.New("case event is missing ids"))
	}
	c.Summary = fmt.Sprintf("%s for %s: %s", c.Category, c.ReferenceID, reason)
	err := h.backoffice.send(ctx, c)
	if refused(err) {
		return eventconsumer.Permanent(err)
	}
	return err
}

func text(e events.DomainEvent, key string) string {
	v, _ := e.Payload[key].(string)
	return v
}
