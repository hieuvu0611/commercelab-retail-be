package k8s_test

import (
	"os"
	"strings"
	"testing"
)

func TestDeploymentSettingsAndMailEgressExist(t *testing.T) {
	read := func(name string) string {
		content, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(content)
	}
	config := read("configmap.yaml")
	for _, key := range []string{"SMTP_ADDR", "SMTP_TLS", "MAIL_FROM", "PUBLIC_WEB_URL", "AUTH_LOGIN_ADDRESS_LIMIT", "DB_ACQUIRE_TIMEOUT", "DB_STATEMENT_TIMEOUT", "DB_LOCK_TIMEOUT"} {
		if !strings.Contains(config, "  "+key+":") {
			t.Errorf("configmap has no %s", key)
		}
	}
	if count := strings.Count(read("deployments.yaml"), "key: SMTP_PASSWORD"); count != 2 {
		t.Errorf("%d deployments read the mail password, want 2", count)
	}
	policies := read("network-policies.yaml")
	for _, want := range []string{"name: allow-mail-egress", "- iam-auth-service", "- notification-service", "port: 25", "port: 465", "port: 587"} {
		if !strings.Contains(policies, want) {
			t.Errorf("network policies lack %q", want)
		}
	}
}
