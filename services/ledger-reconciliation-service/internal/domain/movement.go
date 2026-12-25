package domain

import "time"

type Channel string

const (
	ChannelGateway Channel = "GATEWAY"
	ChannelCarrier Channel = "CARRIER"
	ChannelTill    Channel = "TILL"
)

type MovementKind string

const (
	KindCollection MovementKind = "COLLECTION"
	KindRefund     MovementKind = "REFUND"
)

const (
	MethodCOD     = "COD"
	MethodPOSCash = "POS_CASH"
)

type Movement struct {
	MovementID        string
	Kind              MovementKind
	Channel           Channel
	OrderID           string
	AmountVND         int64
	OccurredAt        time.Time
	EntryID           string
	MatchedBatchID    string
	MatchedLineNumber int
	WrittenOffCaseID  string
}

type MoneyEvent struct {
	EventID    string
	Kind       MovementKind
	Method     string
	OrderID    string
	AmountVND  int64
	OccurredAt time.Time
}

func PostMoneyEvent(e MoneyEvent, actor string) (Movement, JournalEntry, error) {
	if e.EventID == "" || e.OrderID == "" || e.AmountVND <= 0 {
		return Movement{}, JournalEntry{}, ErrMissingField
	}
	entryID := "JE-" + e.EventID
	channel := ChannelGateway
	var entry JournalEntry
	var err error
	switch {
	case e.Kind == KindRefund && e.Method == MethodPOSCash:
		channel = ChannelTill
		entry, err = NewCashRefundIssuedEntry(entryID, e.OrderID, e.OrderID, e.AmountVND, actor)
	case e.Kind == KindRefund:
		entry, err = NewRefundIssuedEntry(entryID, e.OrderID, e.OrderID, e.AmountVND, actor)
	case e.Method == MethodCOD:
		channel = ChannelCarrier
		entry, err = NewCODDeliveryConfirmedEntry(entryID, e.OrderID, "", e.AmountVND, actor)
	default:
		entry, err = NewPaymentCapturedEntry(entryID, e.OrderID, e.AmountVND, actor)
	}
	if err != nil {
		return Movement{}, JournalEntry{}, err
	}
	entry.PostedAt = e.OccurredAt.UTC()
	return Movement{MovementID: e.EventID, Kind: e.Kind, Channel: channel, OrderID: e.OrderID,
		AmountVND: e.AmountVND, OccurredAt: e.OccurredAt.UTC(), EntryID: entryID}, entry, nil
}
