package config

import (
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
)

const (
	ProductionEnv = "production"

	SimulatedPaymentsSwitch = "ALLOW_SIMULATED_PAYMENTS"

	minProductionSecretLength   = 32
	minProductionPasswordLength = 16
	minDistinctCharacters       = 8
)

var (
	placeholderMarkers = []string{"REPLACE_WITH_", "change_in_prod", "dev-only-", "your_aws_"}

	defaultPasswords = []string{
		"postgres_password", "mongo_password", "analytics_secret", "devstorage", "devstorage-secret",
		"iam_secret", "pricing_secret", "inventory_secret", "order_secret", "payment_secret",
		"fulfillment_secret", "ledger_secret", "support_secret", "notify_secret", "Dev-Passw0rd-2026",
	}

	secretKeys = []string{
		"JWT_ACCESS_SECRET", "JWT_ACCESS_SECRET_PREVIOUS", "JWT_REFRESH_SECRET", "JWT_REFRESH_SECRET_PREVIOUS",
		"INTERNAL_SERVICE_TOKEN", "INTERNAL_SERVICE_TOKEN_PREVIOUS", "PAYMENT_WEBHOOK_SECRET",
		"PAYMENT_WEBHOOK_SECRET_PREVIOUS", "CARRIER_WEBHOOK_SECRET", "CARRIER_WEBHOOK_SECRET_PREVIOUS",
		"MFA_ENCRYPTION_KEY", "MFA_ENCRYPTION_KEY_PREVIOUS", "NEXTAUTH_SECRET",
	}

	passwordKeys = []string{
		"POSTGRES_PASSWORD", "MONGO_PASSWORD", "CLICKHOUSE_PASSWORD", "S3_SECRET_KEY",
		"IAM_DB_PASSWORD", "PRICING_DB_PASSWORD", "INVENTORY_DB_PASSWORD", "ORDER_DB_PASSWORD",
		"PAYMENT_DB_PASSWORD", "FULFILLMENT_DB_PASSWORD", "LEDGER_DB_PASSWORD", "SUPPORT_DB_PASSWORD",
		"NOTIFY_DB_PASSWORD",
	}

	forbiddenSwitches = []string{
		"FAULT_INJECTION_ENABLED", "ALLOW_MEMORY_FALLBACK", "PAYMENT_SIMULATOR_ENABLED", "LOCAL_PAYMENT_ENABLED",
	}

	urlSafePassword = regexp.MustCompile(`^[A-Za-z0-9._~-]*$`)
)

func ProductionProblems(values map[string]string) []string {
	var problems []string
	report := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		value := values[name]
		if value == "" {
			continue
		}
		switch {
		case containsAny(value, placeholderMarkers):
			report("%s still holds a placeholder value", name)
		case slices.Contains(secretKeys, name):
			checkStrength(report, name, value, minProductionSecretLength)
		case slices.Contains(passwordKeys, name):
			checkPassword(report, name, value)
		case strings.HasPrefix(name, "DATABASE_URL_") || name == "MONGO_URI":
			checkConnectionURL(report, name, value)
		case name == "CORS_ALLOWED_ORIGINS":
			checkOrigins(report, value)
		case name == "LOCAL_PAYMENT_ENABLED" && values[SimulatedPaymentsSwitch] == "true":
			continue
		case slices.Contains(forbiddenSwitches, name) && value == "true":
			report("%s must not be true in production", name)
		}
	}

	reportReuse(report, values, append(append([]string{}, secretKeys...), passwordKeys...))
	return problems
}

func environment() map[string]string {
	values := map[string]string{}
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		values[name] = value
	}
	return values
}

func containsAny(value string, markers []string) bool {
	return slices.ContainsFunc(markers, func(marker string) bool { return strings.Contains(value, marker) })
}

func checkStrength(report func(string, ...any), name, value string, minLength int) {
	if len(value) < minLength {
		report("%s must be at least %d characters", name, minLength)
		return
	}
	distinct := map[rune]bool{}
	for _, char := range value {
		distinct[char] = true
	}
	if len(distinct) < minDistinctCharacters {
		report("%s is too repetitive; generate it with openssl rand -hex 32", name)
	}
}

func checkPassword(report func(string, ...any), name, value string) {
	if slices.Contains(defaultPasswords, value) {
		report("%s is a default password", name)
		return
	}
	if !urlSafePassword.MatchString(value) {
		report("%s may only contain letters, digits and . _ ~ - because it is placed inside a URL", name)
		return
	}
	checkStrength(report, name, value, minProductionPasswordLength)
}

func checkConnectionURL(report func(string, ...any), name, value string) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.User == nil {
		return
	}
	if password, ok := parsed.User.Password(); ok && slices.Contains(defaultPasswords, password) {
		report("%s uses a default password", name)
	}
}

func checkOrigins(report func(string, ...any), value string) {
	for _, origin := range strings.Split(value, ",") {
		parsed, err := url.Parse(strings.TrimSpace(origin))
		if err != nil || parsed.Scheme != "https" || isLocalHost(parsed.Hostname()) {
			report("CORS_ALLOWED_ORIGINS may only list public https origins")
			return
		}
	}
}

func isLocalHost(host string) bool {
	return host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		host == "::1" || host == "0.0.0.0" || strings.HasPrefix(host, "127.")
}

func reportReuse(report func(string, ...any), values map[string]string, keys []string) {
	owners := map[string]string{}
	for _, name := range keys {
		value := values[name]
		if value == "" {
			continue
		}
		if owner, taken := owners[value]; taken {
			report("%s reuses the value of %s", name, owner)
			continue
		}
		owners[value] = name
	}
}
