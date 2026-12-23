package checkout

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/orders"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/saga"
	"github.com/hieuvu0611/commercelab-retail-be/services/order-checkout-service/internal/snapshot"
)

const PaymentMethodExchange = "EXCHANGE"

var (
	ErrExchangeInvalid       = errors.New("the exchange request is not valid for this order")
	ErrExchangePriceMismatch = errors.New("the replacement does not have the same price as the original unit")
	ErrExchangeFailed        = errors.New("the replacement order could not be created")
	ErrExchangeInProgress    = errors.New("the replacement order is still being created")
)

type ExchangeItem struct {
	SkuID         string
	ReplacesSkuID string
	Quantity      int64
}

type ExchangeInput struct {
	ReturnID        string
	OriginalOrderID string
	WarehouseID     string
	Attempt         int
	Items           []ExchangeItem
}

func (s *Service) CreateExchange(ctx context.Context, in ExchangeInput) (orders.Order, error) {
	if in.ReturnID == "" || in.WarehouseID == "" || in.Attempt < 1 || len(in.Items) == 0 {
		return orders.Order{}, ErrExchangeInvalid
	}
	original, err := s.Orders.Get(ctx, in.OriginalOrderID)
	if err != nil {
		return orders.Order{}, err
	}
	key := fmt.Sprintf("exchange-%s-%d", in.ReturnID, in.Attempt)
	defer s.exchanges.lock(key)()
	sum := sha256.Sum256([]byte(in.ReturnID + "|" + in.OriginalOrderID))
	hash := hex.EncodeToString(sum[:])
	if existing, found, err := s.Orders.Lookup(ctx, original.UserID, key, hash); err != nil || found {
		if err != nil {
			return orders.Order{}, err
		}
		return exchangeReplay(existing)
	}

	built, lines, err := s.buildExchange(ctx, original, in)
	if err != nil {
		return orders.Order{}, err
	}
	source, found, err := s.Snapshots.Get(ctx, original.OrderID)
	if err != nil {
		return orders.Order{}, err
	}
	if !found {
		return orders.Order{}, ErrExchangeInvalid
	}

	defer s.locks.lock(built.OrderID)()
	stored, replayed, err := s.Orders.Create(ctx, key, hash, built)
	if err != nil {
		return orders.Order{}, err
	}
	if replayed {
		return exchangeReplay(stored)
	}
	if err := s.saveExchangeSnapshot(ctx, stored, source.ShippingAddress); err != nil {
		return orders.Order{}, s.abandonExchange(ctx, stored, err, false)
	}
	if err := s.Stock.Reserve(ctx, stored.OrderID, stored.WarehouseID, lines); err != nil {
		return orders.Order{}, s.abandonExchange(ctx, stored, err, !errors.Is(err, ErrOutOfStock))
	}
	if err := s.Stock.Commit(ctx, stored.OrderID); err != nil {
		return orders.Order{}, s.abandonExchange(ctx, stored, err, true)
	}
	confirmed, err := s.Orders.Transition(ctx, stored.OrderID, orders.StatusPending, string(saga.StateConfirmed), saga.PayCaptured, "", s.orderConfirmed(stored, 0))
	if err != nil {
		return orders.Order{}, err
	}
	return confirmed, nil
}

func (s *Service) buildExchange(ctx context.Context, original orders.Order, in ExchangeInput) (orders.Order, []StockLine, error) {
	if s.Catalog == nil {
		return orders.Order{}, nil, ErrInvalidSKU
	}
	paid := make(map[string]int64, len(original.Items))
	for _, it := range original.Items {
		paid[it.SkuID] = it.UnitPriceVND
	}
	var items []orders.Item
	position := map[string]int{}
	var total int64
	for _, wanted := range in.Items {
		price, ordered := paid[wanted.ReplacesSkuID]
		if !ordered || wanted.SkuID == "" || wanted.Quantity < 1 {
			return orders.Order{}, nil, ErrExchangeInvalid
		}
		priced, err := s.Catalog.GetSKUPrice(ctx, wanted.SkuID)
		if err != nil {
			return orders.Order{}, nil, err
		}
		if priced.UnitPriceVND != price {
			return orders.Order{}, nil, ErrExchangePriceMismatch
		}
		amount := price * wanted.Quantity
		total += amount
		if at, merged := position[wanted.SkuID]; merged {
			items[at].Quantity += wanted.Quantity
			items[at].LineDiscountVND += amount
			continue
		}
		position[wanted.SkuID] = len(items)
		items = append(items, orders.Item{SkuID: wanted.SkuID, SkuName: priced.Name, Quantity: wanted.Quantity, UnitPriceVND: price, LineDiscountVND: amount})
	}
	lines := make([]StockLine, len(items))
	for i, it := range items {
		lines[i] = StockLine{SkuID: it.SkuID, Quantity: it.Quantity}
	}
	return orders.Order{
		OrderID: s.newID(), UserID: original.UserID, AddressID: original.AddressID, WarehouseID: in.WarehouseID,
		Status: orders.StatusPending, PaymentMethod: PaymentMethodExchange, PaymentStatus: orders.PaymentUnpaid,
		SubtotalVND: total, DiscountVND: total, Items: items,
	}, lines, nil
}

func (s *Service) saveExchangeSnapshot(ctx context.Context, o orders.Order, address snapshot.Address) error {
	lines := make([]snapshot.Line, len(o.Items))
	for i, it := range o.Items {
		lines[i] = snapshot.Line{SkuID: it.SkuID, SkuName: it.SkuName, Quantity: it.Quantity, UnitPriceVND: it.UnitPriceVND,
			LineDiscountVND: it.LineDiscountVND, AllocatedUnitPaidVND: it.AllocatedUnitPaidVND}
	}
	return s.Snapshots.Save(ctx, snapshot.Snapshot{
		OrderID: o.OrderID, UserID: o.UserID, Channel: orders.ChannelOnline, WarehouseID: o.WarehouseID, ShippingAddress: address,
		Lines: lines, SubtotalVND: o.SubtotalVND, DiscountVND: o.DiscountVND, CreatedAt: o.CreatedAt,
	})
}

func (s *Service) abandonExchange(ctx context.Context, o orders.Order, cause error, stockMayBeHeld bool) error {
	code := failureOf(cause)
	if _, err := s.closePending(ctx, o, code, stockMayBeHeld); err != nil {
		return err
	}
	if errors.Is(cause, ErrOutOfStock) {
		return ErrOutOfStock
	}
	return ErrExchangeFailed
}

func exchangeReplay(o orders.Order) (orders.Order, error) {
	switch o.Status {
	case orders.StatusPending:
		return orders.Order{}, ErrExchangeInProgress
	case string(saga.StateFailedClosed):
		return orders.Order{}, ErrExchangeFailed
	}
	return o, nil
}
