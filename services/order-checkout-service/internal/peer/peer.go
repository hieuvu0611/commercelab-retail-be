// Package peer adapts the other services' HTTP APIs to the interfaces the checkout service needs.
package peer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/svcclient"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/checkout"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/orders"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/snapshot"
)

func trim(base string) string { return strings.TrimRight(base, "/") }

func hasCode(err error, status int, code string) bool {
	var apiErr *svcclient.APIError
	return errors.As(err, &apiErr) && apiErr.Status == status && apiErr.Code == code
}

// Quotes reads quotes from the catalog service.
type Quotes struct {
	base   string
	client *svcclient.Client
}

func NewQuotes(catalogURL string, c *svcclient.Client) *Quotes { return &Quotes{trim(catalogURL), c} }

type quoteView struct {
	IsStale bool `json:"isStale"`
	Quote   struct {
		QuoteID          string                    `json:"quoteId"`
		UserID           string                    `json:"userId"`
		AddressID        string                    `json:"addressId"`
		VoucherCode      string                    `json:"voucherCode"`
		SubtotalVND      int64                     `json:"subtotalVnd"`
		DiscountVND      int64                     `json:"discountVnd"`
		ShippingFeeVND   int64                     `json:"shippingFeeVnd"`
		TotalPayableVND  int64                     `json:"totalPayableVnd"`
		ExpiresAt        time.Time                 `json:"expiresAt"`
		AppliedCampaigns []orders.AppliedPromotion `json:"appliedCampaigns"`
		Lines            []struct {
			SkuID                string `json:"skuId"`
			SkuName              string `json:"skuName"`
			Quantity             int64  `json:"quantity"`
			UnitPriceVND         int64  `json:"unitPriceVnd"`
			LineDiscountVND      int64  `json:"lineDiscountVnd"`
			AllocatedUnitPaidVND int64  `json:"allocatedUnitPaidVnd"`
		} `json:"lines"`
	} `json:"quote"`
}

// Get reads quoteID with the caller's bearer token; the catalog answers 404 for another customer's quote.
func (q *Quotes) Get(ctx context.Context, bearer, quoteID string) (checkout.Quote, error) {
	var view quoteView
	_, err := q.client.Do(ctx, http.MethodGet, q.base+"/api/v1/quotes/"+url.PathEscape(quoteID), svcclient.Options{Bearer: bearer}, nil, &view)
	if hasCode(err, http.StatusNotFound, "QUOTE_NOT_FOUND") {
		return checkout.Quote{}, checkout.ErrQuoteNotFound
	}
	if err != nil {
		return checkout.Quote{}, err
	}
	src := view.Quote
	out := checkout.Quote{
		ID: src.QuoteID, UserID: src.UserID, AddressID: src.AddressID, VoucherCode: src.VoucherCode,
		SubtotalVND: src.SubtotalVND, DiscountVND: src.DiscountVND, ShippingFeeVND: src.ShippingFeeVND, TotalPayableVND: src.TotalPayableVND,
		AppliedPromotions: src.AppliedCampaigns,
		ExpiresAt:         src.ExpiresAt, Stale: view.IsStale,
	}
	for _, l := range src.Lines {
		out.Lines = append(out.Lines, checkout.QuoteLine{SkuID: l.SkuID, SkuName: l.SkuName, Quantity: l.Quantity, UnitPriceVND: l.UnitPriceVND,
			LineDiscountVND: l.LineDiscountVND, AllocatedUnitPaidVND: l.AllocatedUnitPaidVND})
	}
	return out, nil
}

// Stock calls the inventory service's internal reservation API.
type Stock struct {
	base   string
	client *svcclient.Client
}

func NewStock(inventoryURL string, c *svcclient.Client) *Stock { return &Stock{trim(inventoryURL), c} }

func (s *Stock) Reserve(ctx context.Context, orderID, warehouseID string, lines []checkout.StockLine) error {
	type line struct {
		SkuID    string `json:"skuId"`
		Quantity int64  `json:"quantity"`
	}
	wire := make([]line, len(lines))
	for i, l := range lines {
		wire[i] = line{SkuID: l.SkuID, Quantity: l.Quantity}
	}
	body := map[string]any{"orderId": orderID, "warehouseId": warehouseID, "lines": wire}
	_, err := s.client.Do(ctx, http.MethodPost, s.base+"/api/v1/inventory/reservations",
		svcclient.Options{Internal: true, IdempotencyKey: "reserve-" + orderID}, body, nil)
	if hasCode(err, http.StatusConflict, "INSUFFICIENT_STOCK") {
		return checkout.ErrOutOfStock
	}
	return err
}

// AvailabilityBreakdown returns per-warehouse available counts from inventory-warehouse-service.
func (s *Stock) AvailabilityBreakdown(ctx context.Context, skuIDs []string) (map[string]map[string]int64, error) {
	var body struct {
		Warehouses map[string]map[string]int64 `json:"warehouses"`
	}
	endpoint := s.base + "/api/v1/inventory/availability/breakdown?skuIds=" + url.QueryEscape(strings.Join(skuIDs, ","))
	_, err := s.client.Do(ctx, http.MethodGet, endpoint, svcclient.Options{Internal: true}, nil, &body)
	if err != nil {
		return nil, err
	}
	return body.Warehouses, nil
}

// ReserveAllocations atomically reserves stock across 1 or 2 warehouses for a split order.
func (s *Stock) ReserveAllocations(ctx context.Context, orderID string, allocations []checkout.WarehouseAllocation) error {
	type line struct {
		SkuID    string `json:"skuId"`
		Quantity int64  `json:"quantity"`
	}
	type alloc struct {
		WarehouseID string `json:"warehouseId"`
		Lines       []line `json:"lines"`
	}
	wire := make([]alloc, len(allocations))
	for i, a := range allocations {
		lines := make([]line, len(a.Lines))
		for j, l := range a.Lines {
			lines[j] = line{SkuID: l.SkuID, Quantity: l.Quantity}
		}
		wire[i] = alloc{WarehouseID: a.WarehouseID, Lines: lines}
	}
	body := map[string]any{"orderId": orderID, "allocations": wire}
	_, err := s.client.Do(ctx, http.MethodPost, s.base+"/api/v1/inventory/reservations",
		svcclient.Options{Internal: true, IdempotencyKey: "reserve-" + orderID}, body, nil)
	if hasCode(err, http.StatusConflict, "INSUFFICIENT_STOCK") {
		return checkout.ErrOutOfStock
	}
	return err
}

// Release gives the reservation back. A reservation that does not exist (409) counts as released.
func (s *Stock) Release(ctx context.Context, orderID string) error {
	_, err := s.client.Do(ctx, http.MethodPost, s.base+"/api/v1/inventory/reservations/"+url.PathEscape(orderID)+"/release",
		svcclient.Options{Internal: true, IdempotencyKey: "release-" + orderID}, nil, nil)
	if hasCode(err, http.StatusConflict, "RELEASE_RESERVATION_FAILED") {
		return nil
	}
	return err
}

// Payments calls the payment service's internal API.
type Payments struct {
	base   string
	client *svcclient.Client
}

func NewPayments(paymentURL string, c *svcclient.Client) *Payments {
	return &Payments{trim(paymentURL), c}
}

func (p *Payments) CreateAttempt(ctx context.Context, orderID, userID string, amountVND int64) (checkout.Attempt, error) {
	var out struct {
		AttemptID string `json:"attemptId"`
		Status    string `json:"status"`
	}
	_, err := p.client.Do(ctx, http.MethodPost, p.base+"/api/v1/payments/attempts",
		svcclient.Options{Internal: true, IdempotencyKey: "pay-" + orderID},
		map[string]any{"orderId": orderID, "userId": userID, "amountVnd": amountVND, "paymentMethod": "PREPAID"}, &out)
	if err != nil {
		return checkout.Attempt{}, err
	}
	return checkout.Attempt{AttemptID: out.AttemptID, Status: out.Status}, nil
}

func (p *Payments) CreateCODAttempt(ctx context.Context, orderID, userID string, amountVND int64) (checkout.Attempt, error) {
	var out struct {
		AttemptID string `json:"attemptId"`
		Status    string `json:"status"`
	}
	_, err := p.client.Do(ctx, http.MethodPost, p.base+"/api/v1/payments/attempts",
		svcclient.Options{Internal: true, IdempotencyKey: "pay-" + orderID},
		map[string]any{"orderId": orderID, "userId": userID, "amountVnd": amountVND, "paymentMethod": "COD"}, &out)
	if err != nil {
		return checkout.Attempt{}, err
	}
	return checkout.Attempt{AttemptID: out.AttemptID, Status: out.Status}, nil
}

// Commit turns the order's reservation into committed stock. A reservation that cannot be committed (expired,
// released or missing) is ErrReservationLost; committing twice is fine (inventory answers 200).
func (s *Stock) Commit(ctx context.Context, orderID string) error {
	_, err := s.client.Do(ctx, http.MethodPost, s.base+"/api/v1/inventory/reservations/"+url.PathEscape(orderID)+"/commit",
		svcclient.Options{Internal: true, IdempotencyKey: "commit-" + orderID}, nil, nil)
	if hasCode(err, http.StatusConflict, "COMMIT_RESERVATION_FAILED") {
		return checkout.ErrReservationLost
	}
	return err
}

// ExceptionHold extends the reservation to the 30-minute hold while the payment outcome is unknown.
func (s *Stock) ExceptionHold(ctx context.Context, orderID string) error {
	_, err := s.client.Do(ctx, http.MethodPost, s.base+"/api/v1/inventory/reservations/"+url.PathEscape(orderID)+"/exception-hold",
		svcclient.Options{Internal: true, IdempotencyKey: "hold-" + orderID}, nil, nil)
	if hasCode(err, http.StatusNotFound, "RESERVATION_NOT_FOUND") || hasCode(err, http.StatusConflict, "RESERVATION_EXPIRED") ||
		hasCode(err, http.StatusConflict, "EXCEPTION_HOLD_FAILED") {
		return checkout.ErrReservationLost
	}
	return err
}

// CloseAttempt tells the payment service the order is closed. An attempt the payment service does not know
// (the creation call never arrived) counts as closed.
func (p *Payments) CloseAttempt(ctx context.Context, attemptID string) error {
	_, err := p.client.Do(ctx, http.MethodPost, p.base+"/api/v1/payments/attempts/"+url.PathEscape(attemptID)+"/close",
		svcclient.Options{Internal: true, IdempotencyKey: "close-" + attemptID}, nil, nil)
	if hasCode(err, http.StatusNotFound, "PAYMENT_NOT_FOUND") {
		return nil
	}
	return err
}

// CloseAttemptForCancel tells the payment service the order was cancelled: captured money is owed back with the
// reason ORDER_CANCELLED. Like CloseAttempt, an unknown attempt counts as closed.
func (p *Payments) CloseAttemptForCancel(ctx context.Context, attemptID string) error {
	_, err := p.client.Do(ctx, http.MethodPost, p.base+"/api/v1/payments/attempts/"+url.PathEscape(attemptID)+"/close",
		svcclient.Options{Internal: true, IdempotencyKey: "cancel-close-" + attemptID}, map[string]string{"reason": "ORDER_CANCELLED"}, nil)
	if hasCode(err, http.StatusNotFound, "PAYMENT_NOT_FOUND") {
		return nil
	}
	return err
}

// Carts calls the catalog service's internal cart route.
type Carts struct {
	base   string
	client *svcclient.Client
}

func NewCarts(catalogURL string, c *svcclient.Client) *Carts { return &Carts{trim(catalogURL), c} }

// RemoveOrdered removes the purchased SKUs from the customer's cart. Removing what is not there is fine.
func (c *Carts) RemoveOrdered(ctx context.Context, userID string, skuIDs []string) error {
	_, err := c.client.Do(ctx, http.MethodPost, c.base+"/api/v1/carts/internal/ordered-items",
		svcclient.Options{Internal: true, IdempotencyKey: "ordered-" + digest(userID, skuIDs)},
		map[string]any{"userId": userID, "skuIds": skuIDs}, nil)
	return err
}

// digest is a short stable name for "these SKUs of this customer", used as the idempotency key of the cleanup.
func digest(userID string, skuIDs []string) string {
	sum := sha256.Sum256([]byte(userID + "|" + strings.Join(skuIDs, ",")))
	return hex.EncodeToString(sum[:8])
}

// AttemptState reads the payment service's attempt of an order. An order without an attempt is found=false.
func (p *Payments) AttemptState(ctx context.Context, orderID string) (checkout.PaymentState, bool, error) {
	var out struct {
		AttemptID         string `json:"attemptId"`
		Status            string `json:"status"`
		CapturedAmountVND int64  `json:"capturedAmountVnd"`
	}
	_, err := p.client.Do(ctx, http.MethodGet, p.base+"/api/v1/payments/orders/"+url.PathEscape(orderID)+"/attempt",
		svcclient.Options{Internal: true}, nil, &out)
	if hasCode(err, http.StatusNotFound, "PAYMENT_NOT_FOUND") {
		return checkout.PaymentState{}, false, nil
	}
	if err != nil {
		return checkout.PaymentState{}, false, err
	}
	return checkout.PaymentState{AttemptID: out.AttemptID, Status: out.Status, CapturedVND: out.CapturedAmountVND}, true, nil
}

// Addresses reads delivery addresses from the IAM service with the customer's own token.
type Addresses struct {
	base   string
	client *svcclient.Client
}

func NewAddresses(iamURL string, c *svcclient.Client) *Addresses { return &Addresses{trim(iamURL), c} }

// Get returns the address if it is in the token owner's address book (checkout.ErrAddressNotFound otherwise).
// The address is personal data: it is returned to the caller and never logged here.
func (a *Addresses) Get(ctx context.Context, bearer, addressID string) (snapshot.Address, error) {
	var out snapshot.Address
	_, err := a.client.Do(ctx, http.MethodGet, a.base+"/api/v1/users/me/addresses/"+url.PathEscape(addressID), svcclient.Options{Bearer: bearer}, nil, &out)
	var apiErr *svcclient.APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return snapshot.Address{}, checkout.ErrAddressNotFound
	}
	if err != nil {
		return snapshot.Address{}, err
	}
	return out, nil
}

// ReleaseCommitted gives the committed stock of a paid order back. Unlike Release, a refusal is an error:
// inventory answers 409 when the stock already left the warehouse, which must stop the cancellation.
func (s *Stock) ReleaseCommitted(ctx context.Context, orderID string) error {
	_, err := s.client.Do(ctx, http.MethodPost, s.base+"/api/v1/inventory/reservations/"+url.PathEscape(orderID)+"/release-committed",
		svcclient.Options{Internal: true, IdempotencyKey: "release-committed-" + orderID}, nil, nil)
	if hasCode(err, http.StatusConflict, "RELEASE_COMMITTED_FAILED") {
		return checkout.ErrStockHandedOver
	}
	return err
}

func (s *Stock) Handover(ctx context.Context, orderID, warehouseID string) error {
	body := map[string]string{"orderId": orderID, "warehouseId": warehouseID}
	_, err := s.client.Do(ctx, http.MethodPost, s.base+"/api/v1/inventory/internal/shipments/handover",
		svcclient.Options{Internal: true, IdempotencyKey: "handover-" + orderID}, body, nil)
	return err
}

type CatalogPrices struct {
	base   string
	client *svcclient.Client
}

func NewCatalogPrices(catalogURL string, c *svcclient.Client) *CatalogPrices {
	return &CatalogPrices{base: trim(catalogURL), client: c}
}

func (p *CatalogPrices) GetSKUPrice(ctx context.Context, skuID string) (checkout.SKUPricing, error) {
	var out struct {
		SkuID        string `json:"skuId"`
		SkuName      string `json:"skuName"`
		UnitPriceVND int64  `json:"unitPriceVnd"`
	}
	_, err := p.client.Do(ctx, http.MethodGet, p.base+"/api/v1/internal/skus/"+url.PathEscape(skuID)+"/price",
		svcclient.Options{Internal: true}, nil, &out)
	var apiErr *svcclient.APIError
	if errors.As(err, &apiErr) && (apiErr.Status == http.StatusNotFound || apiErr.Status == http.StatusUnprocessableEntity) {
		return checkout.SKUPricing{}, checkout.ErrInvalidSKU
	}
	if err != nil {
		return checkout.SKUPricing{}, err
	}
	if out.UnitPriceVND <= 0 {
		return checkout.SKUPricing{}, checkout.ErrInvalidSKU
	}
	return checkout.SKUPricing{
		SkuID:        out.SkuID,
		Name:         out.SkuName,
		UnitPriceVND: out.UnitPriceVND,
	}, nil
}

// Fulfillment calls the fulfillment service's internal stop route.
type Fulfillment struct {
	base   string
	client *svcclient.Client
}

func NewFulfillment(fulfillmentURL string, c *svcclient.Client) *Fulfillment {
	return &Fulfillment{trim(fulfillmentURL), c}
}

// StopShipment asks fulfillment to stop the parcel of a cancelled order. It is idempotent on both sides.
func (f *Fulfillment) StopShipment(ctx context.Context, r checkout.StopRequest) (checkout.StopResult, error) {
	type line struct {
		SkuID    string `json:"skuId"`
		Quantity int64  `json:"quantity"`
	}
	type parcel struct {
		ParcelSeq    int    `json:"parcelSeq"`
		WarehouseID  string `json:"warehouseId"`
		CodAmountVND int64  `json:"codAmountVnd"`
		Items        []line `json:"items"`
	}
	items := make([]line, len(r.Lines))
	for i, l := range r.Lines {
		items[i] = line{SkuID: l.SkuID, Quantity: l.Quantity}
	}
	parcels := make([]parcel, len(r.Parcels))
	for i, p := range r.Parcels {
		lines := make([]line, len(p.Items))
		for j, it := range p.Items {
			lines[j] = line{SkuID: it.SkuID, Quantity: it.Quantity}
		}
		parcels[i] = parcel{ParcelSeq: p.ParcelSeq, WarehouseID: p.WarehouseID, CodAmountVND: p.CodAmountVND, Items: lines}
	}
	var out struct {
		Result string `json:"result"`
	}
	_, err := f.client.Do(ctx, http.MethodPost, f.base+"/api/v1/shipments/internal/orders/"+url.PathEscape(r.OrderID)+"/stop",
		svcclient.Options{Internal: true, IdempotencyKey: "stop-" + r.OrderID},
		map[string]any{"userId": r.UserID, "warehouseId": r.WarehouseID, "items": items, "parcels": parcels, "paymentMethod": r.PaymentMethod}, &out)
	if err != nil {
		return "", err
	}
	switch res := checkout.StopResult(out.Result); res {
	case checkout.StopStopped, checkout.StopRequested, checkout.StopTooLate:
		return res, nil
	}
	return "", dependency.Wrap(errors.New("fulfillment answered an unknown stop result"))
}
