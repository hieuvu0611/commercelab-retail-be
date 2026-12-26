package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func validEnvironment() map[string]string {
	values := map[string]string{
		"SHOP_DOMAIN": "shop.acme.io", "API_DOMAIN": "api.acme.io", "BACKOFFICE_DOMAIN": "ops.acme.io",
		"NOTIFY_DOMAIN": "events.acme.io", "FILES_DOMAIN": "files.acme.io", "ACME_EMAIL": "owner@acme.io",
		"S3_ACCESS_KEY": "shopstorage", "IMAGE_REGISTRY": "ghcr.io/acme", "CADDY_CERTIFICATES": "public",
	}
	for i, name := range requiredSecrets {
		values[name] = fmt.Sprintf("%02d-0123456789abcdefghijklmnopqrstuvwxyz", i)
	}
	return values
}

func TestCheckAcceptsACompleteEnvironment(t *testing.T) {
	if got := check(validEnvironment()); len(got) != 0 {
		t.Fatalf("unexpected problems: %v", got)
	}
}

func TestCheckRejectsIncompleteOrUnsafeEnvironments(t *testing.T) {
	cases := []struct {
		name, key, value, want string
	}{
		{"missing secret", "JWT_ACCESS_SECRET", "", "JWT_ACCESS_SECRET is required"},
		{"missing domain", "API_DOMAIN", "", "API_DOMAIN is required"},
		{"example domain", "SHOP_DOMAIN", "shop.example.com", "SHOP_DOMAIN must be a real public hostname"},
		{"localhost domain", "API_DOMAIN", "localhost", "API_DOMAIN must be a real public hostname"},
		{"domain with scheme", "API_DOMAIN", "https://api.acme.io", "API_DOMAIN must be a real public hostname"},
		{"duplicate domain", "FILES_DOMAIN", "shop.acme.io", "FILES_DOMAIN repeats SHOP_DOMAIN"},
		{"weak bootstrap password", "BOOTSTRAP_ADMIN_PASSWORD", "admin", "BOOTSTRAP_ADMIN_PASSWORD must be at least 12 characters"},
		{"default password", "POSTGRES_PASSWORD", "postgres_password", "POSTGRES_PASSWORD is a default password"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			values := validEnvironment()
			values[tc.key] = tc.value
			if got := strings.Join(check(values), "; "); !strings.Contains(got, tc.want) {
				t.Fatalf("problems %q do not mention %q", got, tc.want)
			}
		})
	}
}

func TestLocalCertificatesAllowRehearsalHostnames(t *testing.T) {
	values := validEnvironment()
	values["API_DOMAIN"] = "api.shop.test"
	if got := strings.Join(check(values), "; "); !strings.Contains(got, "API_DOMAIN must be a real public hostname") {
		t.Fatalf("public certificates must refuse a .test hostname, got %q", got)
	}
	values["CADDY_CERTIFICATES"] = "local"
	if got := check(values); len(got) != 0 {
		t.Fatalf("unexpected problems: %v", got)
	}
	values["API_DOMAIN"] = "localhost"
	if got := strings.Join(check(values), "; "); !strings.Contains(got, "API_DOMAIN must be a real public hostname") {
		t.Fatalf("local certificates must still refuse localhost, got %q", got)
	}
}

func TestCheckRejectsUnknownCertificateModes(t *testing.T) {
	for _, mode := range []string{"", "selfsigned"} {
		values := validEnvironment()
		values["CADDY_CERTIFICATES"] = mode
		if got := strings.Join(check(values), "; "); !strings.Contains(got, "CADDY_CERTIFICATES must be one of") {
			t.Fatalf("mode %q: problems %q", mode, got)
		}
	}
}

func TestParseEnvFile(t *testing.T) {
	got, err := parseEnv(strings.NewReader("# note\n\nA=1\n B = two words \nC=\"quoted\"\nD='single'\nE=a=b\n"))
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"A": "1", "B": "two words", "C": "quoted", "D": "single", "E": "a=b"} {
		if got[key] != want {
			t.Errorf("%s = %q, want %q", key, got[key], want)
		}
	}
	if _, err := parseEnv(strings.NewReader("broken line\n")); err == nil {
		t.Error("a line without = must be an error")
	}
}

func TestExampleFileIsRefusedUntilFilledIn(t *testing.T) {
	file, err := os.Open("../../.env.production.example")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	values, err := parseEnv(file)
	if err != nil {
		t.Fatal(err)
	}
	problems := strings.Join(check(values), "; ")
	for _, name := range append(append([]string{}, requiredSecrets...), requiredDomains...) {
		if !strings.Contains(problems, name) {
			t.Errorf("the untouched example must be refused for %s", name)
		}
	}
}
