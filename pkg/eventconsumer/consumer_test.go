package eventconsumer

import "testing"

func TestDecodeReadsADomainEvent(t *testing.T) {
	e, err := decode([]byte(`{"eventId":"evt-1","eventType":"order.confirmed.v1","aggregateId":"O-1","payload":{"orderId":"O-1"}}`))
	if err != nil || e.EventID != "evt-1" || e.Payload["orderId"] != "O-1" {
		t.Fatalf("decode = %+v, %v", e, err)
	}
}

func TestDecodeRejectsMalformedAndIdlessEvents(t *testing.T) {
	for _, raw := range []string{`not json`, `{"eventType":"x"}`, `{"eventId":"e"}`} {
		if _, err := decode([]byte(raw)); err == nil {
			t.Errorf("decode(%q) accepted a bad event", raw)
		}
	}
}
