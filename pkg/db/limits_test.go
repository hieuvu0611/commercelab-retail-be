package db

import "testing"

const limitsDSN = "postgres://u:p@127.0.0.1:1/db"

func TestPoolsLimitRunningStatementsAndLockWaits(t *testing.T) {
	t.Setenv(StatementTimeoutEnvVar, "")
	t.Setenv(LockTimeoutEnvVar, "")
	cfg, err := poolConfig(limitsDSN)
	if err != nil {
		t.Fatal(err)
	}
	params := cfg.ConnConfig.RuntimeParams
	if params["statement_timeout"] != "15000" || params["lock_timeout"] != "2000" {
		t.Fatalf("params = %v", params)
	}

	t.Setenv(StatementTimeoutEnvVar, "1m")
	t.Setenv(LockTimeoutEnvVar, "500ms")
	cfg, err = poolConfig(limitsDSN)
	if err != nil {
		t.Fatal(err)
	}
	params = cfg.ConnConfig.RuntimeParams
	if params["statement_timeout"] != "60000" || params["lock_timeout"] != "500" {
		t.Fatalf("params = %v", params)
	}
}

func TestAnInvalidQueryLimitIsRefused(t *testing.T) {
	for _, name := range []string{StatementTimeoutEnvVar, LockTimeoutEnvVar} {
		for _, value := range []string{"0", "-1s", "soon", "500us"} {
			t.Run(name+"="+value, func(t *testing.T) {
				t.Setenv(name, value)
				if _, err := poolConfig(limitsDSN); err == nil {
					t.Fatalf("%q was accepted", value)
				}
			})
		}
	}
}
