package main

import "testing"

func TestParseCommandRequiresItsTarget(t *testing.T) {
	for _, args := range [][]string{nil, {"list"}, {"replay", "-limit", "2"}, {"outbox-replay"}, {"purge", "-group", "g"}} {
		if _, err := parseCommand(args); err == nil {
			t.Errorf("parseCommand(%v) was accepted", args)
		}
	}
	cmd, err := parseCommand([]string{"replay", "-group", "payment-service-cod", "-limit", "3"})
	if err != nil || cmd.name != "replay" || cmd.group != "payment-service-cod" || cmd.limit != 3 {
		t.Fatalf("parseCommand = %+v, %v", cmd, err)
	}
}
