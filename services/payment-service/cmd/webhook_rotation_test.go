package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth/authtest"
	"github.com/hieuvu0611/commercelab-retail-be/services/payment-service/internal/attempt"
	"github.com/hieuvu0611/commercelab-retail-be/services/payment-service/internal/domain"
)

func TestWebhookSignedWithThePreviousSecretIsStillAccepted(t *testing.T) {
	authtest.Configure(t)
	body := `{"eventId":"e","attemptId":"PAY-none","outcome":"FAILED"}`
	for name, options := range map[string]Options{
		"previous": {WebhookSecret: "replacement-secret-0123456789abcdef", PreviousWebhookSecret: webhookSecret},
		"current":  {WebhookSecret: webhookSecret, PreviousWebhookSecret: "replacement-secret-0123456789abcdef"},
	} {
		srv := NewServer(domain.NewPaymentEngine(), attempt.NewMemoryStore(), options)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/payments/webhooks/simulator", strings.NewReader(body))
		req.Header.Set("X-Signature", sign(body))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s secret: status = %d %s, want the signature to pass", name, rec.Code, rec.Body.String())
		}
	}
}
