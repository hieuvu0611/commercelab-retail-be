package main

import (
	"testing"
	"time"
)

func TestCarrierNoticeSignedWithThePreviousSecretIsStillAccepted(t *testing.T) {
	e := webhookEnv(t)
	dispatched(t, e)
	e.srv = NewServer(Deps{Shipments: e.store, Stock: &fakeStock{}, WebhookSecret: "replacement-secret-0123456789abcdef", PreviousWebhookSecret: webhookSecret, Timeline: e.tl, Now: func() time.Time { return t0 }})
	if rec := e.carrier(t, `{"eventId":"c-1","shipmentId":"SHP-O-1","type":"IN_TRANSIT"}`, "sign"); rec.Code != 200 {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
}
