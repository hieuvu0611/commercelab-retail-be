package attempt

import (
	"errors"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
)

var t0 = time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC)

func fresh() Attempt {
	return Attempt{AttemptID: "PAY-O-1", OrderID: "O-1", UserID: "user-lan", IdempotencyKey: "pay-O-1", AmountVND: 660000, Status: StatusProcessing, CreatedAt: t0}
}

func apply(t *testing.T, a Attempt, o Outcome, amount int64, at time.Time) (Attempt, Change) {
	t.Helper()
	next, ch, err := Apply(a, o, amount, at)
	if err != nil {
		t.Fatalf("Apply(%s, %s) = %v", a.Status, o, err)
	}
	return next, ch
}

func TestCapturedFromProcessing(t *testing.T) {
	a, ch := apply(t, fresh(), OutcomeCaptured, 660000, t0.Add(time.Minute))
	if a.Status != StatusCaptured || a.CapturedAmountVND != 660000 || a.OutcomeAt == nil || ch.Replay || ch.LateRefundVND != 0 || ch.CapturedVND != 660000 {
		t.Fatalf("attempt = %+v change = %+v", a, ch)
	}
}

func TestACapturedAmountThatDiffersIsRecordedAsIs(t *testing.T) {
	// The payment service reports facts; the order decides that 650,000 is not 660,000 (P04).
	a, ch := apply(t, fresh(), OutcomeCaptured, 650000, t0)
	if a.Status != StatusCaptured || a.CapturedAmountVND != 650000 || ch.CapturedVND != 650000 {
		t.Fatalf("attempt = %+v change = %+v", a, ch)
	}
}

func TestFailedFromProcessing(t *testing.T) {
	a, _ := apply(t, fresh(), OutcomeFailed, 0, t0)
	if a.Status != StatusFailed || a.CapturedAmountVND != 0 {
		t.Fatalf("attempt = %+v", a)
	}
}

func TestUnknownStartsAThirtyMinuteWindow_SC05(t *testing.T) {
	a, _ := apply(t, fresh(), OutcomeUnknown, 0, t0.Add(time.Minute))
	want := t0.Add(31 * time.Minute) // 10:01 + 30 minutes
	if a.Status != StatusUnknown || a.UnknownDeadline == nil || !a.UnknownDeadline.Equal(want) {
		t.Fatalf("attempt = %+v, want deadline %v", a, want)
	}
	again, ch := apply(t, a, OutcomeUnknown, 0, t0.Add(5*time.Minute))
	if !ch.Replay || !again.UnknownDeadline.Equal(want) {
		t.Fatalf("a repeated UNKNOWN must not extend the window: %+v %+v", again, ch)
	}
}

func TestCaptureInsideTheWindowConfirmsNormally(t *testing.T) {
	u, _ := apply(t, fresh(), OutcomeUnknown, 0, t0.Add(time.Minute))
	a, ch := apply(t, u, OutcomeCaptured, 660000, t0.Add(31*time.Minute)) // exactly at the deadline is still inside
	if a.Status != StatusCaptured || ch.LateRefundVND != 0 {
		t.Fatalf("attempt = %+v change = %+v", a, ch)
	}
}

func TestCaptureAfterTheWindowIsLateAndOwedBack_SC05(t *testing.T) {
	u, _ := apply(t, fresh(), OutcomeUnknown, 0, t0.Add(time.Minute))
	// 10:40: past the 10:31 deadline, even if the sweeper has not marked the attempt expired yet.
	a, ch := apply(t, u, OutcomeCaptured, 660000, t0.Add(40*time.Minute))
	if a.Status != StatusCapturedLate || a.CapturedAmountVND != 660000 || ch.LateRefundVND != 660000 || ch.CapturedVND != 660000 {
		t.Fatalf("attempt = %+v change = %+v", a, ch)
	}
	// And after an explicit expiry.
	e, expired := Expire(u, t0.Add(31*time.Minute+time.Second))
	if !expired || e.Status != StatusExpired30m {
		t.Fatalf("Expire = %+v %v", e, expired)
	}
	late, ch := apply(t, e, OutcomeCaptured, 660000, t0.Add(40*time.Minute))
	if late.Status != StatusCapturedLate || ch.LateRefundVND != 660000 {
		t.Fatalf("late after expiry = %+v %+v", late, ch)
	}
}

func TestExpireOnlyTouchesAnOverdueUnknownAttempt(t *testing.T) {
	u, _ := apply(t, fresh(), OutcomeUnknown, 0, t0)
	if _, expired := Expire(u, t0.Add(29*time.Minute)); expired {
		t.Fatal("expired inside the window")
	}
	if _, expired := Expire(u, t0.Add(30*time.Minute)); expired {
		t.Fatal("expired exactly at the deadline (the window is inclusive)")
	}
	if _, expired := Expire(fresh(), t0.Add(time.Hour)); expired {
		t.Fatal("a PROCESSING attempt must not expire here")
	}
	c, _ := apply(t, fresh(), OutcomeCaptured, 660000, t0)
	if _, expired := Expire(c, t0.Add(time.Hour)); expired {
		t.Fatal("a captured attempt must not expire")
	}
}

func TestFinalOutcomesCannotFlip(t *testing.T) {
	captured, _ := apply(t, fresh(), OutcomeCaptured, 660000, t0)
	failed, _ := apply(t, fresh(), OutcomeFailed, 0, t0)
	for name, tc := range map[string]struct {
		a      Attempt
		o      Outcome
		amount int64
	}{
		"captured then failed":       {captured, OutcomeFailed, 0},
		"captured then unknown":      {captured, OutcomeUnknown, 0},
		"captured then other amount": {captured, OutcomeCaptured, 1},
		"failed then captured":       {failed, OutcomeCaptured, 660000},
		"failed then unknown":        {failed, OutcomeUnknown, 0},
	} {
		if _, _, err := Apply(tc.a, tc.o, tc.amount, t0); !errors.Is(err, ErrFinalOutcome) {
			t.Errorf("%s: err = %v, want ErrFinalOutcome", name, err)
		}
	}
}

func TestRepeatingAFinalOutcomeIsAReplay(t *testing.T) {
	captured, _ := apply(t, fresh(), OutcomeCaptured, 660000, t0)
	again, ch := apply(t, captured, OutcomeCaptured, 660000, t0.Add(time.Hour))
	if !ch.Replay || again.Status != StatusCaptured || ch.CapturedVND != 0 {
		t.Fatalf("replay = %+v %+v", again, ch)
	}
	failed, _ := apply(t, fresh(), OutcomeFailed, 0, t0)
	if _, ch := apply(t, failed, OutcomeFailed, 0, t0); !ch.Replay {
		t.Fatal("repeated FAILED is not a replay")
	}
	u, _ := apply(t, fresh(), OutcomeUnknown, 0, t0)
	late, _ := apply(t, u, OutcomeCaptured, 660000, t0.Add(time.Hour))
	if _, ch := apply(t, late, OutcomeCaptured, 660000, t0.Add(2*time.Hour)); !ch.Replay || ch.LateRefundVND != 0 {
		t.Fatalf("repeated late capture = %+v (must not owe the refund twice)", ch)
	}
}

func TestAFailureAfterTheWindowChangesNothing(t *testing.T) {
	u, _ := apply(t, fresh(), OutcomeUnknown, 0, t0)
	e, _ := Expire(u, t0.Add(time.Hour))
	same, ch := apply(t, e, OutcomeFailed, 0, t0.Add(2*time.Hour))
	if same.Status != StatusExpired30m || !ch.Replay {
		t.Fatalf("failure after expiry = %+v %+v", same, ch)
	}
	if _, ch := apply(t, e, OutcomeUnknown, 0, t0.Add(2*time.Hour)); !ch.Replay {
		t.Fatal("UNKNOWN after expiry is not a replay")
	}
}

func TestFailureInsideTheWindowIsDefinite(t *testing.T) {
	u, _ := apply(t, fresh(), OutcomeUnknown, 0, t0)
	a, _ := apply(t, u, OutcomeFailed, 0, t0.Add(10*time.Minute))
	if a.Status != StatusFailed {
		t.Fatalf("attempt = %+v", a)
	}
}

func TestUnknownOutcomeIsRejected(t *testing.T) {
	if _, _, err := Apply(fresh(), Outcome("MAYBE"), 0, t0); !errors.Is(err, ErrInvalidOutcome) {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := Apply(fresh(), OutcomeCaptured, -5, t0); !errors.Is(err, ErrInvalidOutcome) {
		t.Fatalf("negative amount err = %v", err)
	}
	if _, _, err := Apply(fresh(), OutcomeCaptured, 0, t0); !errors.Is(err, ErrInvalidOutcome) {
		t.Fatalf("zero capture err = %v", err)
	}
}

func eventTypes(evs []events.DomainEvent) []string {
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = e.EventType
	}
	return out
}

func TestEventsForAnnounceCaptureUnknownAndLateRefund(t *testing.T) {
	cur := fresh()
	captured, ch := apply(t, cur, OutcomeCaptured, 660000, t0)
	evs := EventsFor(cur, captured, ch, t0)
	if len(evs) != 1 || evs[0].EventType != events.EventPaymentCaptured || evs[0].AggregateID != "O-1" ||
		evs[0].Payload["amountVnd"] != int64(660000) || evs[0].Payload["expectedAmountVnd"] != int64(660000) || evs[0].Payload["late"] != false {
		t.Fatalf("captured events = %+v", evs)
	}
	if evs[0].Payload["paymentMethod"] != MethodPrepaid {
		t.Fatalf("captured method = %v", evs[0].Payload["paymentMethod"])
	}
	cash := cur
	cash.PaymentMethod, cash.Status = MethodCOD, StatusCODPending
	collected, cashChange := apply(t, cash, OutcomeCODCollected, 660000, t0)
	if got := EventsFor(cash, collected, cashChange, t0); len(got) != 1 || got[0].Payload["paymentMethod"] != MethodCOD {
		t.Fatalf("cash captured events = %+v", got)
	}

	unknown, ch := apply(t, cur, OutcomeUnknown, 0, t0.Add(time.Minute))
	evs = EventsFor(cur, unknown, ch, t0)
	if got := eventTypes(evs); len(got) != 1 || got[0] != events.EventPaymentUnknown30m || evs[0].Payload["unknownDeadline"] != "2026-11-15T10:31:00Z" {
		t.Fatalf("unknown events = %+v", evs)
	}
	again, ch := apply(t, unknown, OutcomeUnknown, 0, t0.Add(5*time.Minute))
	if evs := EventsFor(unknown, again, ch, t0); len(evs) != 0 {
		t.Fatalf("a repeated unknown must announce nothing: %+v", evs)
	}

	closed, _, _ := Close(unknown, t0.Add(time.Hour))
	late, ch := apply(t, closed, OutcomeCaptured, 660000, t0.Add(2*time.Hour))
	if got := eventTypes(EventsFor(closed, late, ch, t0)); len(got) != 2 || got[0] != events.EventPaymentCaptured || got[1] != events.EventPaymentLateRefundNeed {
		t.Fatalf("late events = %v", got)
	}
	failed, ch := apply(t, cur, OutcomeFailed, 0, t0)
	if evs := EventsFor(cur, failed, ch, t0); len(evs) != 0 {
		t.Fatalf("a failure announces nothing here: %+v", evs)
	}
}

func TestCloseEndsAnAttemptWithoutMoney(t *testing.T) {
	for _, from := range []string{StatusProcessing, StatusUnknown} {
		a := fresh()
		a.Status = from
		closed, ch, err := Close(a, t0.Add(time.Hour))
		if err != nil || closed.Status != StatusExpired30m || ch.Replay || ch.LateRefundVND != 0 || ch.CapturedVND != 0 {
			t.Fatalf("close %s = %+v %+v %v", from, closed, ch, err)
		}
		// Money arriving after the order was closed is late: it is refunded, never confirmed.
		late, lch := apply(t, closed, OutcomeCaptured, 660000, t0.Add(2*time.Hour))
		if late.Status != StatusCapturedLate || lch.LateRefundVND != 660000 {
			t.Fatalf("capture after close = %+v %+v", late, lch)
		}
	}
}

func TestCloseOfACapturedAttemptOwesTheMoneyBack(t *testing.T) {
	captured, _ := apply(t, fresh(), OutcomeCaptured, 660000, t0)
	closed, ch, err := Close(captured, t0.Add(time.Hour))
	if err != nil || closed.Status != StatusCapturedLate || ch.LateRefundVND != 660000 || ch.CapturedVND != 0 || ch.Replay {
		t.Fatalf("close captured = %+v %+v %v", closed, ch, err)
	}
	again, ch, err := Close(closed, t0.Add(2*time.Hour))
	if err != nil || !ch.Replay || again.Status != StatusCapturedLate {
		t.Fatalf("second close = %+v %+v %v", again, ch, err)
	}
}

func TestCloseOfFinishedAttemptsChangesNothing(t *testing.T) {
	failed, _ := apply(t, fresh(), OutcomeFailed, 0, t0)
	if got, ch, err := Close(failed, t0); err != nil || !ch.Replay || got.Status != StatusFailed {
		t.Fatalf("close failed = %+v %+v %v", got, ch, err)
	}
	expired := fresh()
	expired.Status = StatusExpired30m
	if got, ch, err := Close(expired, t0); err != nil || !ch.Replay || got.Status != StatusExpired30m {
		t.Fatalf("close expired = %+v %+v %v", got, ch, err)
	}
}

func TestACancellationMayKeepPartOfTheCapturedMoney(t *testing.T) {
	paid := Attempt{Status: StatusCaptured, AmountVND: 660000, CapturedAmountVND: 660000}
	got, ch, err := CloseFor(paid, t0, ReasonOrderCancelled, 30000)
	if err != nil || got.Status != StatusCapturedLate || ch.LateRefundVND != 630000 {
		t.Fatalf("close = %+v %+v %v", got, ch, err)
	}
	if _, _, err := CloseFor(paid, t0, ReasonOrderCancelled, 660001); !errors.Is(err, ErrInvalidOutcome) {
		t.Fatalf("keeping more than was captured = %v", err)
	}
	if _, ch, err := CloseFor(got, t0, ReasonOrderCancelled, 30000); err != nil || !ch.Replay {
		t.Fatalf("repeat = %+v %v", ch, err)
	}
}

func TestACancellationNeverOwesMoneyAlreadyRefundedOrReserved(t *testing.T) {
	ch := Change{LateRefundVND: 660000}
	if got := ch.withoutAlreadyRefunded(Summary{RefundedVND: 100000, RefundPending: 200000}); got.LateRefundVND != 360000 {
		t.Fatalf("owed = %d", got.LateRefundVND)
	}
	if got := ch.withoutAlreadyRefunded(Summary{RefundedVND: 660000}); got.LateRefundVND != 0 {
		t.Fatalf("owed = %d", got.LateRefundVND)
	}
}

func TestAReturnedCashParcelAfterALegacyVoidOrAPartialReport(t *testing.T) {
	cod := Attempt{AttemptID: "PAY-1", PaymentMethod: MethodCOD, Status: StatusCODPending, AmountVND: 100}
	voided := CODParcel{ShipmentID: "SHP-1", TotalParcels: 1}
	got, _, err := applyCODParcel(cod, voided, nil, 1, t0)
	if err != nil || got.Status != StatusCODCancelled {
		t.Fatalf("void = %+v %v", got, err)
	}
	collected := CODParcel{ShipmentID: "SHP-1", TotalParcels: 1, Collected: true, AmountVND: 100}
	redelivered, ch, err := applyCODParcel(got, collected, &voided, 1, t0)
	if err != nil || redelivered.Status != StatusCOLLECTED || ch.CapturedVND != 100 {
		t.Fatalf("collection after a legacy void = %+v %+v %v", redelivered, ch, err)
	}
	if _, ch, err := applyCODParcel(redelivered, voided, &collected, 1, t0); err != nil || !ch.Replay {
		t.Fatalf("return after cash was taken = %+v %v", ch, err)
	}
}
