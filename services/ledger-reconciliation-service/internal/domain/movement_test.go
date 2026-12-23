package domain

import (
	"testing"
	"time"
)

func TestPostMoneyEvent(t *testing.T) {
	at := time.Date(2026, 11, 16, 8, 30, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		kind    MovementKind
		method  string
		channel Channel
		debit   string
		credit  string
	}{
		"prepaid collection": {KindCollection, "PREPAID", ChannelGateway, "1120", "5110"},
		"cash collection":    {KindCollection, MethodCOD, ChannelCarrier, "1310", "5110"},
		"prepaid refund":     {KindRefund, "PREPAID", ChannelGateway, "5210", "1120"},
		"cash order refund":  {KindRefund, MethodCOD, ChannelGateway, "5210", "1120"},
	} {
		t.Run(name, func(t *testing.T) {
			movement, entry, err := PostMoneyEvent(MoneyEvent{EventID: "evt-1", Kind: tc.kind, Method: tc.method, OrderID: "O-1", AmountVND: 660000, OccurredAt: at}, "tester")
			if err != nil {
				t.Fatal(err)
			}
			want := Movement{MovementID: "evt-1", Kind: tc.kind, Channel: tc.channel, OrderID: "O-1", AmountVND: 660000, OccurredAt: at, EntryID: "JE-evt-1"}
			if movement != want {
				t.Fatalf("movement = %+v", movement)
			}
			if entry.EntryID != "JE-evt-1" || !entry.PostedAt.Equal(at) || len(entry.Postings) != 2 ||
				entry.Postings[0].AccountCode != tc.debit || entry.Postings[0].Direction != DirectionDebit ||
				entry.Postings[1].AccountCode != tc.credit || entry.Postings[1].Direction != DirectionCredit {
				t.Fatalf("entry = %+v", entry)
			}
		})
	}
	for name, event := range map[string]MoneyEvent{
		"no event id": {Kind: KindCollection, OrderID: "O-1", AmountVND: 1},
		"no order":    {EventID: "e", Kind: KindCollection, AmountVND: 1},
		"no amount":   {EventID: "e", Kind: KindCollection, OrderID: "O-1"},
		"negative":    {EventID: "e", Kind: KindRefund, OrderID: "O-1", AmountVND: -1},
	} {
		if _, _, err := PostMoneyEvent(event, "tester"); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
