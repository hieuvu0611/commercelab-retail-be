package auth

import (
	"strings"
	"testing"
)

func TestPreviousAccessSecretStaysAcceptedDuringRotation(t *testing.T) {
	older, newer, refresh := strings.Repeat("o", 32), strings.Repeat("n", 32), strings.Repeat("r", 32)
	t.Cleanup(Reset)
	sign := func(access string) (string, string) {
		if err := Configure(Secrets{Access: access, Refresh: refresh}); err != nil {
			t.Fatal(err)
		}
		token, err := SignAccessToken(Identity{UserID: "u1", Role: "CUSTOMER"})
		if err != nil {
			t.Fatal(err)
		}
		challenge, err := SignChallengeToken("u1", "fingerprint")
		if err != nil {
			t.Fatal(err)
		}
		return token, challenge
	}
	oldToken, oldChallenge := sign(older)
	newToken, newChallenge := sign(newer)

	for name, secrets := range map[string]Secrets{
		"prepared":  {Access: older, Refresh: refresh, PreviousAccess: newer},
		"activated": {Access: newer, Refresh: refresh, PreviousAccess: older},
	} {
		if err := Configure(secrets); err != nil {
			t.Fatal(err)
		}
		for _, token := range []string{oldToken, newToken} {
			if _, err := ParseAccessToken(token); err != nil {
				t.Fatalf("%s: access token refused: %v", name, err)
			}
		}
		for _, challenge := range []string{oldChallenge, newChallenge} {
			if _, err := ParseChallengeToken(challenge); err != nil {
				t.Fatalf("%s: challenge refused: %v", name, err)
			}
		}
	}

	if err := Configure(Secrets{Access: newer, Refresh: refresh}); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseAccessToken(oldToken); err == nil {
		t.Fatal("finished rotation must refuse the old access token")
	}
	if _, err := ParseChallengeToken(oldChallenge); err == nil {
		t.Fatal("finished rotation must refuse the old challenge token")
	}
}
