package attempt

import (
	"slices"
	"time"
)

const (
	MethodPOSCash = "POS_CASH"
	MethodPOSCard = "POS_CARD"
)

type CounterSale struct {
	OrderID       string
	CashierID     string
	PaymentMethod string
	AmountVND     int64
	SoldAt        time.Time
}

func (s CounterSale) attempt() (Attempt, error) {
	if s.OrderID == "" || s.AmountVND <= 0 || s.SoldAt.IsZero() || !slices.Contains([]string{MethodPOSCash, MethodPOSCard}, s.PaymentMethod) {
		return Attempt{}, ErrInvalidOutcome
	}
	soldAt := s.SoldAt.UTC()
	return Attempt{
		AttemptID: "PAY-" + s.OrderID, OrderID: s.OrderID, UserID: s.CashierID, IdempotencyKey: "counter-sale-" + s.OrderID,
		PaymentMethod: s.PaymentMethod, AmountVND: s.AmountVND, CapturedAmountVND: s.AmountVND, Status: StatusCOLLECTED,
		OutcomeAt: &soldAt, CreatedAt: soldAt,
	}, nil
}
