package seed

import "testing"

func TestDemoDataNeedsSimulatedPaymentsInProduction(t *testing.T) {
	cases := []struct {
		name, environment, simulated string
		allowed                      bool
	}{
		{"development", "dev", "", true},
		{"unset environment", "", "", true},
		{"real shop", "production", "false", false},
		{"learning server", "production", "true", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			values := map[string]string{"APP_ENV": tc.environment, "ALLOW_SIMULATED_PAYMENTS": tc.simulated}
			err := CheckAllowed(func(name string) string { return values[name] })
			if (err == nil) != tc.allowed {
				t.Fatalf("err = %v, want allowed=%v", err, tc.allowed)
			}
		})
	}
}
