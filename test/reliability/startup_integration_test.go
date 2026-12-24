//go:build integration

package reliability

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const startupLimit = 60 * time.Second

var services = []string{
	"api-gateway", "catalog-pricing-service", "fulfillment-shipping-service", "iam-auth-service",
	"inventory-warehouse-service", "ledger-reconciliation-service", "notification-service",
	"order-checkout-service", "payment-service",
}

func build(t *testing.T, service string) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), service)
	command := exec.Command("go", "build", "-o", binary, "../../services/"+service+"/cmd")
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", service, err, out)
	}
	return binary
}

func refusal(t *testing.T, binary string, env ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), startupLimit)
	defer cancel()
	command := exec.CommandContext(ctx, binary)
	command.Env = append([]string{"PATH=" + os.Getenv("PATH"), "APP_ENV=staging"}, env...)
	out, err := command.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("still running after %s:\n%s", startupLimit, out)
	}
	if err == nil {
		t.Fatalf("exited with status 0:\n%s", out)
	}
	return string(out)
}

func TestServicesRefuseToStartWithoutUsableSecrets(t *testing.T) {
	long := strings.Repeat("s", 64)
	for _, service := range services {
		t.Run(service, func(t *testing.T) {
			binary := build(t, service)
			cases := map[string]struct {
				env  []string
				want string
			}{
				"missing": {want: "JWT_ACCESS_SECRET is required"},
				"short":   {env: []string{"JWT_ACCESS_SECRET=short", "JWT_REFRESH_SECRET=" + long}, want: "JWT_ACCESS_SECRET must be at least 32 bytes"},
			}
			for name, tc := range cases {
				t.Run(name, func(t *testing.T) {
					if out := refusal(t, binary, tc.env...); !strings.Contains(out, tc.want) {
						t.Fatalf("output lacks %q:\n%s", tc.want, out)
					}
				})
			}
		})
	}
}
