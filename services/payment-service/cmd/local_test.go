package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/services/payment-service/internal/attempt"
	"github.com/hieuvu0611/commercelab-retail-be/services/payment-service/internal/domain"
)

func localServer(t *testing.T, enabled bool, roll int) *fixture {
	t.Helper()
	f := newFixture(t, false)
	f.srv = NewServer(domain.NewPaymentEngine(), f.store, Options{
		WebhookSecret: webhookSecret, Orders: f.orders,
		Local: LocalPayment{Enabled: enabled, FailurePercent: 30, Roll: func() int { return roll }},
	})
	if _, _, err := f.store.Create(context.Background(), attempt.Attempt{
		AttemptID: "PAY-O-1", OrderID: "O-1", UserID: "user-a", IdempotencyKey: "k1", AmountVND: 100_000, PaymentMethod: "PREPAID",
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func processAs(f *fixture, user string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/payments/local/PAY-O-1/process", nil)
	req.Header.Set("Authorization", "Bearer "+token(user))
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	return rec
}

func TestLocalPaymentOutcomeFollowsTheFailureRate(t *testing.T) {
	cases := map[string]struct {
		roll int
		want string
	}{
		"below the failure rate": {roll: 29, want: attempt.StatusFailed},
		"at the failure rate":    {roll: 30, want: attempt.StatusCaptured},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := localServer(t, true, tc.roll)
			if rec := processAs(f, "user-a"); rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			if got := f.orders.statuses(); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("order was told %v, want %s", got, tc.want)
			}
		})
	}
}

func TestLocalPaymentRepeatKeepsTheFirstResult(t *testing.T) {
	f := localServer(t, true, 99)
	processAs(f, "user-a")
	if rec := processAs(f, "user-a"); rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	stored, err := f.store.Get(context.Background(), "PAY-O-1")
	if err != nil || stored.Status != attempt.StatusCaptured || stored.CapturedAmountVND != 100_000 {
		t.Fatalf("unexpected attempt %+v: %v", stored, err)
	}
}

func TestLocalPaymentIsOwnerOnlyAndOffByDefault(t *testing.T) {
	if rec := processAs(localServer(t, true, 99), "user-b"); rec.Code != http.StatusNotFound {
		t.Fatalf("another customer got %d", rec.Code)
	}
	if rec := processAs(localServer(t, false, 99), "user-a"); rec.Code != http.StatusNotFound {
		t.Fatalf("disabled endpoint answered %d", rec.Code)
	}
}

func TestLoadLocalPayment(t *testing.T) {
	env := map[string]string{localEnabledEnv: "true"}
	got, err := loadLocalPayment(func(k string) string { return env[k] })
	if err != nil || !got.Enabled || got.FailurePercent != defaultLocalFailurePercent {
		t.Fatalf("unexpected defaults %+v: %v", got, err)
	}
	env[localFailurePercentEnv] = "101"
	if _, err := loadLocalPayment(func(k string) string { return env[k] }); err == nil {
		t.Fatal("a failure rate above 100 must be rejected")
	}
}

func TestSimulatedPaymentsNeedASandboxEnvironment(t *testing.T) {
	cases := []struct {
		name         string
		environment  string
		simulator    bool
		localEnabled bool
		refused      bool
	}{
		{"unset with simulator", "", true, false, true},
		{"unset with local payment", "", false, true, true},
		{"production with simulator", "production", true, false, true},
		{"production with local payment", "production", false, true, true},
		{"unknown with local payment", "qa", false, true, true},
		{"dev with both", "dev", true, true, false},
		{"staging with both", "staging", true, true, false},
		{"production without simulated money", "production", false, false, false},
		{"unset without simulated money", "", false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := requireSandbox(tc.environment, tc.simulator, tc.localEnabled, false)
			if refused := err != nil; refused != tc.refused {
				t.Fatalf("requireSandbox(%q, %v, %v) = %v, refused should be %v", tc.environment, tc.simulator, tc.localEnabled, err, tc.refused)
			}
		})
	}
}

func TestProductionTakesSimulatedPaymentsOnlyWhenTheOperatorSaysNoMoneyIsTaken(t *testing.T) {
	if err := requireSandbox("production", false, true, true); err != nil {
		t.Fatalf("local payments on a learning server: %v", err)
	}
	if err := requireSandbox("production", true, false, true); err == nil {
		t.Fatal("the shopper-chosen simulator must stay refused")
	}
}
