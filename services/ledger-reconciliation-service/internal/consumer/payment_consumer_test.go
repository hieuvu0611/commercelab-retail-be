package consumer

import (
	"context"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/services/ledger-reconciliation-service/internal/repository"
)

func moneyEvent(id, eventType, method string, amount int64) events.DomainEvent {
	payload := map[string]any{"orderId": "O-PAY", "amountVnd": float64(amount)}
	if method != "" {
		payload["paymentMethod"] = method
	}
	return events.DomainEvent{EventID: id, EventType: eventType, AggregateType: "Payment", AggregateID: "O-PAY", OccurredAt: time.Now().UTC(), Payload: payload}
}

func TestPaymentHandlerPostsEveryMoneyEventOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		events   []events.DomainEvent
		entries  int
		balances map[string]int64
	}{
		"prepaid capture delivered twice": {
			events:  []events.DomainEvent{moneyEvent("e1", events.EventPaymentCaptured, "PREPAID", 660000), moneyEvent("e1", events.EventPaymentCaptured, "PREPAID", 660000)},
			entries: 1, balances: map[string]int64{"1120": 660000, "1310": 0, "5110": 660000},
		},
		"cash capture delivered twice": {
			events:  []events.DomainEvent{moneyEvent("e2", events.EventPaymentCaptured, "COD", 500000), moneyEvent("e2", events.EventPaymentCaptured, "COD", 500000)},
			entries: 1, balances: map[string]int64{"1120": 0, "1310": 500000, "5110": 500000},
		},
		"refund delivered twice": {
			events:  []events.DomainEvent{moneyEvent("e3", events.EventPaymentRefunded, "PREPAID", 100000), moneyEvent("e3", events.EventPaymentRefunded, "PREPAID", 100000)},
			entries: 1, balances: map[string]int64{"1120": -100000, "5210": -100000},
		},
		"two parcels of one order": {
			events:  []events.DomainEvent{moneyEvent("e4", events.EventPaymentCaptured, "COD", 500000), moneyEvent("e5", events.EventPaymentCaptured, "COD", 160000)},
			entries: 2, balances: map[string]int64{"1310": 660000},
		},
		"no payment method": {
			events:  []events.DomainEvent{moneyEvent("e6", events.EventPaymentCaptured, "", 660000)},
			entries: 0, balances: map[string]int64{"1120": 0},
		},
		"unrelated event": {
			events:  []events.DomainEvent{moneyEvent("e7", events.EventPaymentUnknown30m, "PREPAID", 660000)},
			entries: 0, balances: map[string]int64{"1120": 0},
		},
		"no amount": {
			events:  []events.DomainEvent{moneyEvent("e8", events.EventPaymentCaptured, "PREPAID", 0)},
			entries: 0, balances: map[string]int64{"1120": 0},
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			repo := repository.NewLedgerRepository(nil)
			handler := &PaymentHandler{Repo: repo}
			for _, event := range tc.events {
				if err := handler.Handle(ctx, event); err != nil {
					t.Fatal(err)
				}
			}
			_, total, err := repo.ListJournalEntries(ctx, "", 50, 0)
			if err != nil || total != tc.entries {
				t.Fatalf("entries = %d, %v", total, err)
			}
			for code, want := range tc.balances {
				account, err := repo.GetAccount(ctx, code)
				if err != nil || account.BalanceVND != want {
					t.Errorf("account %s = %d, want %d (%v)", code, account.BalanceVND, want, err)
				}
			}
		})
	}
}
