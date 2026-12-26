package config

import (
	"strings"
	"testing"
)

const (
	firstStrong  = "0123456789abcdef0123456789abcdef"
	secondStrong = "fedcba9876543210fedcba9876543210"
)

func TestProductionProblems(t *testing.T) {
	cases := []struct {
		name   string
		values map[string]string
		want   string
	}{
		{"placeholder", map[string]string{"SMTP_PASSWORD": "REPLACE_WITH_SMTP_PASSWORD"}, "SMTP_PASSWORD still holds a placeholder"},
		{"example secret", map[string]string{"JWT_ACCESS_SECRET": "commerce_lab_access_secret_key_change_in_prod"}, "JWT_ACCESS_SECRET still holds a placeholder"},
		{"development secret", map[string]string{"INTERNAL_SERVICE_TOKEN": "dev-only-internal_service_token-never-use-in-production"}, "INTERNAL_SERVICE_TOKEN still holds a placeholder"},
		{"short secret", map[string]string{"CARRIER_WEBHOOK_SECRET": "abc123"}, "CARRIER_WEBHOOK_SECRET must be at least 32 characters"},
		{"repetitive secret", map[string]string{"JWT_ACCESS_SECRET": strings.Repeat("ab", 20)}, "JWT_ACCESS_SECRET is too repetitive"},
		{"reused secret", map[string]string{"JWT_ACCESS_SECRET": firstStrong, "JWT_REFRESH_SECRET": firstStrong}, "JWT_REFRESH_SECRET reuses the value of JWT_ACCESS_SECRET"},
		{"default db password", map[string]string{"IAM_DB_PASSWORD": "iam_secret"}, "IAM_DB_PASSWORD is a default password"},
		{"default postgres password", map[string]string{"POSTGRES_PASSWORD": "postgres_password"}, "POSTGRES_PASSWORD is a default password"},
		{"short db password", map[string]string{"MONGO_PASSWORD": "k3j9x2"}, "MONGO_PASSWORD must be at least 16 characters"},
		{"password that breaks URLs", map[string]string{"ORDER_DB_PASSWORD": "abcd@efgh/1234567890"}, "ORDER_DB_PASSWORD may only contain letters, digits"},
		{"reused password", map[string]string{"IAM_DB_PASSWORD": firstStrong, "ORDER_DB_PASSWORD": firstStrong}, "ORDER_DB_PASSWORD reuses the value of IAM_DB_PASSWORD"},
		{"default password inside a DSN", map[string]string{"DATABASE_URL_IAM": "postgres://iam_svc_user:iam_secret@db:5432/x"}, "DATABASE_URL_IAM uses a default password"},
		{"default password inside the Mongo URI", map[string]string{"MONGO_URI": "mongodb://mongo_admin:mongo_password@mongodb:27017/x"}, "MONGO_URI uses a default password"},
		{"localhost origin", map[string]string{"CORS_ALLOWED_ORIGINS": "https://shop.acme.io,http://localhost:3000"}, "CORS_ALLOWED_ORIGINS"},
		{"wildcard origin", map[string]string{"CORS_ALLOWED_ORIGINS": "*"}, "CORS_ALLOWED_ORIGINS"},
		{"plain http origin", map[string]string{"CORS_ALLOWED_ORIGINS": "http://shop.acme.io"}, "CORS_ALLOWED_ORIGINS"},
		{"fault injection", map[string]string{"FAULT_INJECTION_ENABLED": "true"}, "FAULT_INJECTION_ENABLED must not be true"},
		{"payment simulator", map[string]string{"PAYMENT_SIMULATOR_ENABLED": "true"}, "PAYMENT_SIMULATOR_ENABLED must not be true"},
		{"local payments", map[string]string{"LOCAL_PAYMENT_ENABLED": "true"}, "LOCAL_PAYMENT_ENABLED must not be true"},
		{"memory fallback", map[string]string{"ALLOW_MEMORY_FALLBACK": "true"}, "ALLOW_MEMORY_FALLBACK must not be true"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := strings.Join(ProductionProblems(tc.values), "; ")
			if !strings.Contains(got, tc.want) {
				t.Fatalf("problems %q do not mention %q", got, tc.want)
			}
		})
	}
}

func TestProductionProblemsAcceptsStrongValuesAndNeverEchoesThem(t *testing.T) {
	good := map[string]string{
		"JWT_ACCESS_SECRET":           firstStrong,
		"JWT_REFRESH_SECRET":          secondStrong,
		"JWT_REFRESH_SECRET_PREVIOUS": "",
		"IAM_DB_PASSWORD":             "q7Lm2Xr9Tz4Bn8Wd",
		"DATABASE_URL_IAM":            "postgres://iam_svc_user:q7Lm2Xr9Tz4Bn8Wd@postgres:5432/commerce_lab",
		"CORS_ALLOWED_ORIGINS":        "https://shop.acme.io",
	}
	if got := ProductionProblems(good); len(got) != 0 {
		t.Fatalf("unexpected problems: %v", got)
	}
	leaky := ProductionProblems(map[string]string{"CARRIER_WEBHOOK_SECRET": "hunter2"})
	if strings.Contains(strings.Join(leaky, " "), "hunter2") {
		t.Fatal("a secret value leaked into a problem message")
	}
}

func TestLoaderAppliesProductionRulesOnlyInProduction(t *testing.T) {
	for env, wantError := range map[string]bool{"production": true, "staging": false, "dev": false} {
		t.Run(env, func(t *testing.T) {
			t.Setenv("APP_ENV", env)
			t.Setenv("IAM_DB_PASSWORD", "iam_secret")
			if err := NewLoader().Err(); (err != nil) != wantError {
				t.Fatalf("APP_ENV=%s: err = %v", env, err)
			}
		})
	}
}

func TestTheLearningSwitchAllowsOnlySelfResolvingPayments(t *testing.T) {
	allowed := map[string]string{"ALLOW_SIMULATED_PAYMENTS": "true", "LOCAL_PAYMENT_ENABLED": "true"}
	if problems := ProductionProblems(allowed); len(problems) != 0 {
		t.Fatalf("problems = %v", problems)
	}
	chosenByTheShopper := map[string]string{"ALLOW_SIMULATED_PAYMENTS": "true", "PAYMENT_SIMULATOR_ENABLED": "true"}
	if got := strings.Join(ProductionProblems(chosenByTheShopper), "; "); !strings.Contains(got, "PAYMENT_SIMULATOR_ENABLED") {
		t.Fatalf("problems = %q", got)
	}
}
