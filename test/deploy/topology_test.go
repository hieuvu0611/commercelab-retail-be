package deploy_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func topology(t *testing.T, env []string, arguments ...string) (string, error) {
	t.Helper()
	command := exec.Command("python3", append([]string{"../../scripts/topology.py"}, arguments...)...)
	command.Env = append(os.Environ(), env...)
	output, err := command.CombinedOutput()
	return string(output), err
}

func TestTopologyCountsWhichInstanceAnsweredAndSpotsMixedVersions(t *testing.T) {
	var turn, mixed atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		replica := turn.Add(1) % 2
		version := "v2"
		if mixed.Load() == 1 && replica == 1 {
			version = "v1"
		}
		w.Header().Add("X-Served-By", "service=api-gateway; instance=g; address=10.0.0."+strconv.FormatInt(replica, 10)+":8080; version="+version)
	}))
	defer server.Close()

	output, err := topology(t, nil, "--url", server.URL, "--requests", "4", "--expect-version", "v2")

	if err != nil || !strings.Contains(output, "10.0.0.0:8080") || !strings.Contains(output, "10.0.0.1:8080") {
		t.Fatalf("err=%v\n%s", err, output)
	}
	mixed.Store(1)
	output, err = topology(t, nil, "--url", server.URL, "--requests", "4", "--expect-version", "v2")
	if err == nil || !strings.Contains(output, "version v1 answered") {
		t.Fatalf("a replica on the old version went unnoticed: %v\n%s", err, output)
	}
}

func TestTopologyListsContainersAndReportsMissingServices(t *testing.T) {
	bin := t.TempDir()
	stub := `#!/usr/bin/env bash
case "$1" in
  ps) echo abc ;;
  inspect) echo '[{"Name":"/shop-api-gateway-1","Config":{"Labels":{"com.docker.compose.service":"api-gateway"}},"State":{"Running":true,"Status":"running","StartedAt":"2026-12-26T10:00:00Z","Health":{"Status":"healthy"}},"NetworkSettings":{"Networks":{"net":{"IPAddress":"172.30.0.5"}}}}]' ;;
  exec) echo '{"version":"v9"}' ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}

	output, err := topology(t, []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}, "--project", "shop")

	if err == nil || !strings.Contains(output, "172.30.0.5:8080") || !strings.Contains(output, "v9") ||
		!strings.Contains(output, "payment-service has no container") {
		t.Fatalf("err=%v\n%s", err, output)
	}
}
