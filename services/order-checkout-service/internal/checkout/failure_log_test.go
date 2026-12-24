package checkout

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/middleware"
)

func placeAndCaptureLog(t *testing.T, f *fixture, method string) string {
	t.Helper()
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	ctx := middleware.WithCorrelationID(context.Background(), "req-trace-1")
	if _, _, err := f.svc.Place(ctx, lan, "key-1", "Q-1", method); err != nil {
		t.Fatal(err)
	}
	return logged.String()
}

func TestDependencyFailuresAreLoggedWithTheStepAndRequestID(t *testing.T) {
	outage := dependency.Wrap(errors.New("timeout"))
	for name, tc := range map[string]struct {
		method string
		breaks func(*fixture)
		want   string
	}{
		"stock reservation": {breaks: func(f *fixture) { f.stock.reserveFn = func() error { return outage } }, want: "inventory stock reservation failed"},
		"payment attempt":   {breaks: func(f *fixture) { f.payments.failure = outage }, want: "payment attempt creation failed"},
		"stock commit":      {method: PaymentMethodCOD, breaks: func(f *fixture) { f.stock.commitErr = outage }, want: "inventory stock commit failed"},
		"cod attempt":       {method: PaymentMethodCOD, breaks: func(f *fixture) { f.payments.failure = outage }, want: "payment COD attempt creation failed"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture()
			tc.breaks(f)

			logged := placeAndCaptureLog(t, f, tc.method)

			for _, want := range []string{tc.want, "correlationId=req-trace-1"} {
				if !strings.Contains(logged, want) {
					t.Fatalf("log lacks %q:\n%s", want, logged)
				}
			}
		})
	}
}

func TestSellingOutIsNotLoggedAsAFailure(t *testing.T) {
	f := newFixture()
	f.stock.reserveFn = func() error { return ErrOutOfStock }

	if logged := placeAndCaptureLog(t, f, ""); strings.Contains(logged, "failed") {
		t.Fatalf("an ordinary refusal was logged as a failure:\n%s", logged)
	}
}
