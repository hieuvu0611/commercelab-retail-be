package mfa

import (
	"testing"
	"time"
)

func TestCodeFromAPhoneClockThirtySecondsOffIsAccepted(t *testing.T) {
	secret, _, err := NewSecret("skew@example.com")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, offset := range []time.Duration{-30 * time.Second, 30 * time.Second} {
		code, err := CodeAt(secret, now.Add(offset))
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := MatchStep(secret, code, now); !ok {
			t.Errorf("code from a clock %s off was refused", offset)
		}
	}
}
