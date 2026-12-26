package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/config"
)

const minBootstrapPasswordLength = 12

var (
	requiredSecrets = []string{
		"JWT_ACCESS_SECRET", "JWT_REFRESH_SECRET", "INTERNAL_SERVICE_TOKEN", "PAYMENT_WEBHOOK_SECRET",
		"CARRIER_WEBHOOK_SECRET", "MFA_ENCRYPTION_KEY", "NEXTAUTH_SECRET",
		"POSTGRES_PASSWORD", "MONGO_PASSWORD", "CLICKHOUSE_PASSWORD", "S3_SECRET_KEY",
		"IAM_DB_PASSWORD", "PRICING_DB_PASSWORD", "INVENTORY_DB_PASSWORD", "ORDER_DB_PASSWORD",
		"PAYMENT_DB_PASSWORD", "FULFILLMENT_DB_PASSWORD", "LEDGER_DB_PASSWORD", "SUPPORT_DB_PASSWORD",
		"NOTIFY_DB_PASSWORD",
	}
	requiredDomains  = []string{"SHOP_DOMAIN", "API_DOMAIN", "BACKOFFICE_DOMAIN", "NOTIFY_DOMAIN", "FILES_DOMAIN"}
	requiredSettings = []string{"ACME_EMAIL", "S3_ACCESS_KEY", "IMAGE_REGISTRY"}
	reservedSuffixes = []string{"localhost", "example.com", "example.org", "example.net", ".local", ".invalid"}
	allowedModes     = map[string][]string{"FRONTEND_HOSTING": {"server", "external"}, "CADDY_CERTIFICATES": {"public", "local"}}
)

const (
	rehearsalSuffix   = ".test"
	localCertificates = "local"
)

func check(values map[string]string) []string {
	var problems []string
	required := append(append(append([]string{}, requiredSecrets...), requiredDomains...), requiredSettings...)
	for _, name := range required {
		if values[name] == "" {
			problems = append(problems, name+" is required")
		}
	}

	owners := map[string]string{}
	for _, name := range requiredDomains {
		domain := values[name]
		if domain == "" {
			continue
		}
		if !isPublicHostname(domain, values["CADDY_CERTIFICATES"] == localCertificates) {
			problems = append(problems, name+" must be a real public hostname such as shop.your-domain.com, without scheme or path")
		}
		if owner, taken := owners[domain]; taken {
			problems = append(problems, name+" repeats "+owner+"; every service needs its own hostname")
		}
		owners[domain] = name
	}

	if password := values["BOOTSTRAP_ADMIN_PASSWORD"]; password != "" && len(password) < minBootstrapPasswordLength {
		problems = append(problems, fmt.Sprintf("BOOTSTRAP_ADMIN_PASSWORD must be at least %d characters", minBootstrapPasswordLength))
	}

	for _, name := range slices.Sorted(maps.Keys(allowedModes)) {
		if value := values[name]; value != "" && !slices.Contains(allowedModes[name], value) {
			problems = append(problems, name+" must be one of "+strings.Join(allowedModes[name], ", "))
		}
	}

	return append(problems, config.ProductionProblems(values)...)
}

func isPublicHostname(domain string, rehearsal bool) bool {
	if !strings.Contains(domain, ".") || strings.ContainsAny(domain, "/: _*") || strings.HasPrefix(domain, "127.") {
		return false
	}
	if strings.HasSuffix(domain, rehearsalSuffix) {
		return rehearsal
	}
	for _, suffix := range reservedSuffixes {
		if strings.HasSuffix(domain, suffix) {
			return false
		}
	}
	return true
}

func parseEnv(source io.Reader) (map[string]string, error) {
	values := map[string]string{}
	scanner := bufio.NewScanner(source)
	for number := 1; scanner.Scan(); number++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, found := strings.Cut(line, "=")
		if !found {
			return nil, fmt.Errorf("line %d is not NAME=value", number)
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		values[strings.TrimSpace(name)] = value
	}
	return values, scanner.Err()
}

func run(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: preflight <env-file>")
	}
	file, err := os.Open(args[0])
	if err != nil {
		return err
	}
	defer file.Close()
	values, err := parseEnv(file)
	if err != nil {
		return err
	}
	if problems := check(values); len(problems) > 0 {
		return errors.New("FAIL environment:\n  - " + strings.Join(problems, "\n  - "))
	}
	return nil
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("PASS environment: no placeholder, default, weak or reused values")
}
