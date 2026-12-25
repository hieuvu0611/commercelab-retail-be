package auth

import (
	"github.com/hieuvu0611/commercelab-retail-be/pkg/config/configtest"
	"strings"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/config"
)

func variedKey(prefix string) string {
	return prefix + "0123456789abcdefghijklmnopqrstuv"
}

func TestRefreshTokensSurviveAKeyRotationWhileThePreviousKeyIsConfigured(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	t.Setenv(config.AppEnvVar, "production")
	configtest.IsolateFromHostEnvironment(t)
	oldKey, newKey := variedKey("old-"), variedKey("new-")
	load := func(current, previous string) {
		t.Setenv(AccessSecretEnvVar, variedKey("access-"))
		t.Setenv(RefreshSecretEnvVar, current)
		t.Setenv(PreviousRefreshSecretEnvVar, previous)
		l := config.NewLoader()
		LoadSecrets(l)
		if l.Err() != nil {
			t.Fatalf("load: %v", l.Err())
		}
	}

	load(oldKey, "")
	issuedBefore, err := SignRefreshToken("u", "CUSTOMER", "NONE", "tok-1")
	if err != nil {
		t.Fatal(err)
	}

	load(newKey, oldKey)
	if claims, err := ParseRefreshToken(issuedBefore); err != nil || claims.ID != "tok-1" {
		t.Fatalf("token from the previous key: %v", err)
	}
	issuedAfter, err := SignRefreshToken("u", "CUSTOMER", "NONE", "tok-2")
	if err != nil {
		t.Fatal(err)
	}

	load(newKey, "")
	if _, err := ParseRefreshToken(issuedBefore); err == nil {
		t.Fatal("the previous key must stop working once it is removed")
	}
	if _, err := ParseRefreshToken(issuedAfter); err != nil {
		t.Fatalf("new tokens must be signed with the new key: %v", err)
	}
}

func TestAWeakPreviousRefreshKeyIsRefused(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	t.Setenv(config.AppEnvVar, "production")
	configtest.IsolateFromHostEnvironment(t)
	t.Setenv(AccessSecretEnvVar, variedKey("access-"))
	t.Setenv(RefreshSecretEnvVar, variedKey("new-"))
	t.Setenv(PreviousRefreshSecretEnvVar, "short")

	l := config.NewLoader()
	LoadSecrets(l)
	if l.Err() == nil || !strings.Contains(l.Err().Error(), PreviousRefreshSecretEnvVar) {
		t.Fatalf("err = %v", l.Err())
	}
}
