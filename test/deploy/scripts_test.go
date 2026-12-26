package deploy_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	appconfig "github.com/hieuvu0611/commercelab-retail-be/pkg/config"
)

const fakeDocker = `#!/bin/sh
echo "tag=${IMAGE_TAG:-none} $*" >> "$FAKE_LOG"
case "$*" in
  *" ps -q "*) echo "$FAKE_OLD" ;;
  *" up "*"--scale ${FAKE_UNHEALTHY:-none}="*) exit 1 ;;
  *" up "*caddy*) [ "$IMAGE_TAG" != "$FAKE_BROKEN_TAG" ] || exit 1 ;;
  *" run --rm --no-deps migrate"*) [ "$IMAGE_TAG" != "$FAKE_BROKEN_MIGRATION" ] || exit 1 ;;
  *" config"*) printf '%s\n' "$FAKE_CONFIG" ;;
  "ps -q "*) for last in "$@"; do :; done; echo "cid-${last##*=}" ;;
esac
exit 0
`

type harness struct {
	t    *testing.T
	root string
	dir  string
	env  []string
}

func newHarness(t *testing.T, extra ...string) *harness {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write(t, filepath.Join(dir, "docker"), fakeDocker, 0o755)
	write(t, filepath.Join(dir, "prod.env"), "IMAGE_REGISTRY=registry.acme.io/shop\nAPI_DOMAIN=api.acme.io\n", 0o600)
	env := []string{
		"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + dir,
		"ENV_FILE=" + filepath.Join(dir, "prod.env"),
		"DEPLOY_STATE_DIR=" + filepath.Join(dir, "state"),
		"FAKE_LOG=" + filepath.Join(dir, "docker.log"),
		"PREFLIGHT_COMMAND=true",
		"BACKUP_COMMAND=true",
		"VERIFY_COMMAND=true",
		"VERIFY_ATTEMPTS=1",
	}
	return &harness{t: t, root: root, dir: dir, env: append(env, extra...)}
}

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) run(script string, args ...string) (string, error) {
	command := exec.Command("bash", append([]string{filepath.Join(h.root, "scripts", script)}, args...)...)
	command.Env = h.env
	output, err := command.CombinedOutput()
	return string(output), err
}

func (h *harness) dockerCalls() string {
	raw, err := os.ReadFile(filepath.Join(h.dir, "docker.log"))
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return string(raw)
}

func (h *harness) release(name string) string {
	raw, err := os.ReadFile(filepath.Join(h.dir, "state", name))
	if err != nil {
		return ""
	}
	return string(raw)
}

func assertOrder(t *testing.T, log string, fragments ...string) {
	t.Helper()
	offset := 0
	for _, fragment := range fragments {
		index := strings.Index(log[offset:], fragment)
		if index < 0 {
			t.Fatalf("%q is missing or out of order in:\n%s", fragment, log)
		}
		offset += index + len(fragment)
	}
}

func TestShellScriptsParse(t *testing.T) {
	files, err := filepath.Glob("../../scripts/*.sh")
	if err != nil {
		t.Fatal(err)
	}
	libraries, err := filepath.Glob("../../scripts/lib/*.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range append(files, libraries...) {
		if output, err := exec.Command("bash", "-n", file).CombinedOutput(); err != nil {
			t.Errorf("%s: %s", file, output)
		}
	}
}

func TestDeployMigratesBeforeSwitchingAndRecordsReleases(t *testing.T) {
	h := newHarness(t)
	if output, err := h.run("deploy.sh", "v1"); err != nil {
		t.Fatalf("first deploy: %v\n%s", err, output)
	}
	assertOrder(t, h.dockerCalls(), " pull migrate api-gateway", "up -d --no-build --wait --wait-timeout 300 postgres",
		"run --rm --no-deps migrate", "up -d --no-build --no-deps --wait --wait-timeout 600 api-gateway", "caddy reload")
	if got := h.release("current"); got != "IMAGE_TAG=v1\nFRONTEND_TAG=v1\n" {
		t.Fatalf("current = %q", got)
	}
	if output, err := h.run("deploy.sh", "v2", "--frontend-tag", "web7"); err != nil {
		t.Fatalf("second deploy: %v\n%s", err, output)
	}
	if got := h.release("previous"); got != "IMAGE_TAG=v1\nFRONTEND_TAG=v1\n" {
		t.Fatalf("previous = %q", got)
	}
	if got := h.release("current"); got != "IMAGE_TAG=v2\nFRONTEND_TAG=web7\n" {
		t.Fatalf("current = %q", got)
	}
}

func TestDeployRollsBackAnUnhealthyRelease(t *testing.T) {
	h := newHarness(t, "FAKE_BROKEN_TAG=bad")
	if output, err := h.run("deploy.sh", "v1"); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	output, err := h.run("deploy.sh", "bad")
	if err == nil {
		t.Fatalf("an unhealthy release must exit non-zero:\n%s", output)
	}
	assertOrder(t, h.dockerCalls(), "tag=bad compose", "tag=v1 compose")
	if !strings.Contains(output, "v1 is running again") {
		t.Fatalf("output:\n%s", output)
	}
	if got := h.release("current"); got != "IMAGE_TAG=v1\nFRONTEND_TAG=v1\n" {
		t.Fatalf("current = %q", got)
	}
}

func TestDeployRollsBackWhenVerificationFails(t *testing.T) {
	h := newHarness(t)
	if output, err := h.run("deploy.sh", "v1"); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	write(t, filepath.Join(h.dir, "verify"), "#!/bin/sh\n[ \"$IMAGE_TAG\" != v2 ]\n", 0o755)
	h.env = append(h.env, "VERIFY_COMMAND="+filepath.Join(h.dir, "verify"))
	output, err := h.run("deploy.sh", "v2")
	if err == nil || !strings.Contains(output, "v1 is running again") {
		t.Fatalf("err=%v\n%s", err, output)
	}
}

func TestDeployStopsBeforeSwitching(t *testing.T) {
	cases := map[string][]string{
		"migration fails": {"FAKE_BROKEN_MIGRATION=v2"},
		"preflight fails": {"PREFLIGHT_COMMAND=false"},
		"backup fails":    {"BACKUP_COMMAND=false"},
	}
	for name, failure := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			if output, err := h.run("deploy.sh", "v1"); err != nil {
				t.Fatalf("%v\n%s", err, output)
			}
			h.env = append(h.env, failure...)
			output, err := h.run("deploy.sh", "v2")
			if err == nil {
				t.Fatalf("expected failure:\n%s", output)
			}
			if strings.Contains(h.dockerCalls(), "tag=v2 compose --project-directory "+h.root+" -f "+h.root+"/docker-compose.yml -f "+h.root+"/docker-compose.prod.yml --env-file "+h.dir+"/prod.env --profile app up -d --no-build --no-deps") {
				t.Fatalf("the application was switched:\n%s", h.dockerCalls())
			}
			if got := h.release("current"); got != "IMAGE_TAG=v1\nFRONTEND_TAG=v1\n" {
				t.Fatalf("current = %q", got)
			}
		})
	}
}

func TestDeployWithAnExternalFrontendNeverTouchesTheFrontendImage(t *testing.T) {
	h := newHarness(t, "FRONTEND_HOSTING=external")
	for _, args := range [][]string{{"v1"}, {"v2", "--build"}} {
		if output, err := h.run("deploy.sh", args...); err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
	}
	if output, err := h.run("rollback.sh"); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	calls := h.dockerCalls()
	for _, call := range strings.Split(calls, "\n") {
		if strings.HasSuffix(call, " frontend") || strings.Contains(call, "/frontend:") {
			t.Errorf("the frontend was touched: %s", call)
		}
	}
	if !strings.Contains(calls, "docker-compose.external-frontend.yml") {
		t.Fatalf("the external frontend override is missing:\n%s", calls)
	}
	if got := h.release("current"); got != "IMAGE_TAG=v1\nFRONTEND_TAG=\n" {
		t.Fatalf("current = %q", got)
	}
	if output, err := h.run("deploy.sh", "v3", "--frontend-tag", "web1"); err == nil {
		t.Fatalf("a frontend tag must be refused:\n%s", output)
	}
}

func TestDemoCatalogueNeedsSimulatedPayments(t *testing.T) {
	h := newHarness(t)
	if output, err := h.run("deploy.sh", "v1"); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	if output, err := h.run("load-demo-catalogue.sh"); err == nil || strings.Contains(h.dockerCalls(), "/app/seed") {
		t.Fatalf("a real shop must be refused: %v\n%s", err, output)
	}
	h.env = append(h.env, "ALLOW_SIMULATED_PAYMENTS=true")
	if output, err := h.run("load-demo-catalogue.sh"); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	assertOrder(t, h.dockerCalls(), "--entrypoint /app/seed migrate", "--entrypoint /app/seed-stock migrate", "catalog-pricing-service")
}

func TestVerifyDeployChecksOnlyCorsForAnExternalShop(t *testing.T) {
	good := stack(t, false, false)
	h := newHarness(t, "FRONTEND_HOSTING=external", "SHOP_DOMAIN=shop.acme.io")
	output, err := h.run("verify-deploy.sh", good.URL, "--env-file", filepath.Join(h.dir, "prod.env"))
	if err != nil || !strings.Contains(output, "PASS   CORS allows the shop origin") || !strings.Contains(output, "SKIP   storefront pages") {
		t.Fatalf("err=%v\n%s", err, output)
	}
}

func TestDeployRefusesMovingTags(t *testing.T) {
	h := newHarness(t)
	if output, err := h.run("deploy.sh", "latest"); err == nil {
		t.Fatalf("latest must be refused:\n%s", output)
	}
	if calls := h.dockerCalls(); calls != "" {
		t.Fatalf("docker was called:\n%s", calls)
	}
}

func TestDeployDryRunTouchesNothing(t *testing.T) {
	h := newHarness(t)
	output, err := h.run("deploy.sh", "v1", "--dry-run")
	if err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	if !strings.Contains(output, "DRY-RUN: docker compose") || h.dockerCalls() != "" || h.release("current") != "" {
		t.Fatalf("dry run had side effects:\n%s\n%s", output, h.dockerCalls())
	}
}

func TestRollbackSwapsReleases(t *testing.T) {
	h := newHarness(t)
	if output, err := h.run("rollback.sh"); err == nil {
		t.Fatalf("nothing to roll back to:\n%s", output)
	}
	for _, tag := range []string{"v1", "v2"} {
		if output, err := h.run("deploy.sh", tag); err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
	}
	if output, err := h.run("rollback.sh"); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	if h.release("current") != "IMAGE_TAG=v1\nFRONTEND_TAG=v1\n" || h.release("previous") != "IMAGE_TAG=v2\nFRONTEND_TAG=v1\n" {
		t.Fatalf("current=%q previous=%q", h.release("current"), h.release("previous"))
	}
}

func TestPreflight(t *testing.T) {
	cases := []struct {
		name  string
		env   []string
		mode  os.FileMode
		fails string
	}{
		{"clean", []string{`FAKE_CONFIG=published: "443"`}, 0o600, ""},
		{"exposed database", []string{`FAKE_CONFIG=published: "5432"`}, 0o600, "FAIL unexpected published ports: 5432"},
		{"rejected values", []string{"PREFLIGHT_BINARY=false"}, 0o600, "FAIL environment values"},
		{"readable secrets", nil, 0o644, "FAIL env file is readable by others"},
		{"full disk", []string{"PREFLIGHT_MIN_DISK_GB=100000000"}, 0o600, "FAIL disk"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, "PREFLIGHT_BINARY=true", "PREFLIGHT_MIN_DISK_GB=0")
			h.env = append(h.env, tc.env...)
			if err := os.Chmod(filepath.Join(h.dir, "prod.env"), tc.mode); err != nil {
				t.Fatal(err)
			}
			output, err := h.run("preflight.sh", "--skip-network")
			if tc.fails == "" && err != nil {
				t.Fatalf("%v\n%s", err, output)
			}
			if tc.fails != "" && (err == nil || !strings.Contains(output, tc.fails)) {
				t.Fatalf("expected %q, err=%v\n%s", tc.fails, err, output)
			}
		})
	}
}

func stack(t *testing.T, exposeMetrics, anyOrigin bool) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if anyOrigin {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		} else if origin := r.Header.Get("Origin"); origin == "http://"+r.Host || origin == "https://shop.acme.io" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		switch r.URL.Path {
		case "/health":
			_, _ = w.Write([]byte(`{"data":{"redisConnected":true}}`))
		case "/api/v1/products", "/", "/api/auth/providers":
			w.WriteHeader(http.StatusOK)
		case "/api/v1/orders", "/api/v1/backoffice/metrics":
			w.WriteHeader(http.StatusUnauthorized)
		case "/files/":
			w.WriteHeader(http.StatusForbidden)
		case "/api/v1/auth/login":
			w.WriteHeader(http.StatusBadRequest)
		case "/metrics":
			if !exposeMetrics {
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestVerifyDeploy(t *testing.T) {
	h := newHarness(t)
	good := stack(t, false, false)
	output, err := h.run("verify-deploy.sh", good.URL, "--web", good.URL, "--backoffice", good.URL, "--notification", good.URL,
		"--files", good.URL+"/files")
	if err != nil || !strings.Contains(output, "All checks passed") {
		t.Fatalf("%v\n%s", err, output)
	}
	bad := stack(t, true, true)
	output, err = h.run("verify-deploy.sh", bad.URL)
	if err == nil {
		t.Fatalf("expected failures:\n%s", output)
	}
	for _, want := range []string{"FAIL   metrics are not public", "FAIL   CORS refuses unknown origins"} {
		if !strings.Contains(output, want) {
			t.Errorf("missing %q in:\n%s", want, output)
		}
	}
	output, err = h.run("verify-deploy.sh", "http://127.0.0.1:1")
	if err == nil || !strings.Contains(output, "FAIL   API health") {
		t.Fatalf("a dead server must fail: %v\n%s", err, output)
	}
}

func TestBackupAge(t *testing.T) {
	h := newHarness(t)
	backups := filepath.Join(h.dir, "backups")
	if output, err := h.run("backup-age.sh", "--out", backups); err == nil {
		t.Fatalf("no backup must fail:\n%s", output)
	}
	latest := filepath.Join(backups, "20260101T000000Z")
	if err := os.MkdirAll(latest, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := func(age time.Duration) {
		write(t, filepath.Join(latest, "manifest"), "createdEpoch="+strconv.FormatInt(time.Now().Add(-age).Unix(), 10)+"\n", 0o600)
	}
	manifest(time.Hour)
	if output, err := h.run("backup-age.sh", "--out", backups); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	manifest(48 * time.Hour)
	if output, err := h.run("backup-age.sh", "--out", backups); err == nil {
		t.Fatalf("a stale backup must fail:\n%s", output)
	}
}

func TestProductionComposeExposesOnlyTheProxy(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker is not installed")
	}
	names := []string{"SHOP_DOMAIN", "API_DOMAIN", "BACKOFFICE_DOMAIN", "NOTIFY_DOMAIN", "FILES_DOMAIN", "ACME_EMAIL",
		"NEXTAUTH_SECRET", "JWT_ACCESS_SECRET", "JWT_REFRESH_SECRET",
		"INTERNAL_SERVICE_TOKEN", "PAYMENT_WEBHOOK_SECRET", "CARRIER_WEBHOOK_SECRET", "MFA_ENCRYPTION_KEY", "S3_ACCESS_KEY", "S3_SECRET_KEY", "POSTGRES_PASSWORD", "MONGO_PASSWORD", "CLICKHOUSE_PASSWORD"}
	for _, service := range []string{"IAM", "PRICING", "INVENTORY", "ORDER", "PAYMENT", "FULFILLMENT", "LEDGER", "SUPPORT", "NOTIFY"} {
		names = append(names, service+"_DB_PASSWORD")
	}
	lines := make([]string, len(names))
	for i, name := range names {
		lines[i] = name + "=" + strconv.Itoa(i) + "-0123456789abcdefghijklmnop.acme.io"
	}
	envFile := filepath.Join(t.TempDir(), "prod.env")
	write(t, envFile, strings.Join(lines, "\n")+"\n", 0o600)
	assertCaddyAliases(t, envFile, 5)
	assertCaddyAliases(t, envFile, 4, "-f", "docker-compose.external-frontend.yml")
	command := exec.Command("docker", "compose", "-f", "docker-compose.yml", "-f", "docker-compose.prod.yml",
		"--env-file", envFile, "--profile", "app", "config", "--format", "json")
	command.Dir = "../.."
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	raw, err := command.Output()
	if err != nil {
		t.Fatalf("compose config: %v", err)
	}
	var config struct {
		Services map[string]struct {
			Ports       []any             `json:"ports"`
			Restart     string            `json:"restart"`
			Logging     map[string]any    `json:"logging"`
			MemoryLimit any               `json:"mem_limit"`
			Environment map[string]string `json:"environment"`
		} `json:"services"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	for name, service := range config.Services {
		if name != "caddy" && len(service.Ports) != 0 {
			t.Errorf("%s publishes ports", name)
		}
		if name != "migrate" && service.Restart != "unless-stopped" {
			t.Errorf("%s restart = %q", name, service.Restart)
		}
		if service.Logging == nil || service.MemoryLimit == nil {
			t.Errorf("%s has no log rotation or memory limit", name)
		}
		if service.Environment["APP_ENV"] == "production" {
			if problems := appconfig.ProductionProblems(service.Environment); len(problems) != 0 {
				t.Errorf("%s would refuse to start: %v", name, problems)
			}
		}
		for key, value := range service.Environment {
			for _, leaked := range []string{"_secret@", "mongo_password", "postgres_password", "://localhost"} {
				if strings.Contains(value, leaked) {
					t.Errorf("%s %s keeps a development value", name, key)
				}
			}
		}
	}
}

func assertCaddyAliases(t *testing.T, envFile string, want int, overrides ...string) {
	t.Helper()
	args := append([]string{"compose", "-f", "docker-compose.yml", "-f", "docker-compose.prod.yml"}, overrides...)
	command := exec.Command("docker", append(args, "--env-file", envFile, "--profile", "app", "config", "--format", "json")...)
	command.Dir = "../.."
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	raw, err := command.Output()
	if err != nil {
		t.Fatalf("compose config: %v", err)
	}
	var config struct {
		Services map[string]struct {
			Networks map[string]struct {
				Aliases []string `json:"aliases"`
				Address string   `json:"ipv4_address"`
			} `json:"networks"`
		} `json:"services"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	if _, present := config.Services["frontend"]; present != (len(overrides) == 0) {
		t.Fatalf("frontend present = %v with %v", present, overrides)
	}
	network := config.Services["caddy"].Networks["default"]
	if len(network.Aliases) != want || network.Address != "172.30.0.2" {
		t.Fatalf("caddy network with %v = %+v, want %d aliases at 172.30.0.2", overrides, network, want)
	}
}

func TestEnvValueStripsOnlySurroundingQuotes(t *testing.T) {
	h := newHarness(t)
	write(t, filepath.Join(h.dir, "prod.env"), "A=\"quoted value\"\nB=sync \"$BACKUP_PATH\"\nC='single'\n", 0o600)
	command := exec.Command("bash", "-c", `source "$0"; printf '%s|%s|%s' "$(env_value A)" "$(env_value B)" "$(env_value C)"`,
		filepath.Join(h.root, "scripts/lib/deploy-common.sh"))
	command.Env = h.env
	output, err := command.CombinedOutput()
	if err != nil || string(output) != `quoted value|sync "$BACKUP_PATH"|single` {
		t.Fatalf("%v: %s", err, output)
	}
}

func backupFixture(t *testing.T, dir string) string {
	t.Helper()
	backup := filepath.Join(dir, "20260101T000000Z")
	if err := os.MkdirAll(backup, 0o700); err != nil {
		t.Fatal(err)
	}
	sums := ""
	for _, name := range []string{"postgres.dump", "postgres.counts", "mongo.archive", "mongo.counts", "objects.tar.gz", "objects.count"} {
		write(t, filepath.Join(backup, name), name, 0o600)
		sums += fmt.Sprintf("%x  ./%s\n", sha256.Sum256([]byte(name)), name)
	}
	write(t, filepath.Join(backup, "SHA256SUMS"), sums, 0o600)
	write(t, filepath.Join(backup, "manifest"), "createdEpoch=1\n", 0o600)
	return backup
}

func TestRestoreBringsTheSchemaUpToTheRunningReleaseBeforeStartingWriters(t *testing.T) {
	h := newHarness(t)
	if output, err := h.run("deploy.sh", "v3"); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	if err := os.Remove(filepath.Join(h.dir, "docker.log")); err != nil {
		t.Fatal(err)
	}
	output, err := h.run("restore.sh", backupFixture(t, h.dir), "--yes-replace-all-data")
	if err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	assertOrder(t, h.dockerCalls(), "stop cid-api-gateway", "pg_restore", "mongorestore", "run --rm --no-deps migrate", "start cid-api-gateway")
	if !strings.Contains(h.dockerCalls(), "tag=v3 compose") {
		t.Fatalf("migrations must use the running release:\n%s", h.dockerCalls())
	}
}

func TestDeployStartsNewInstancesBeforeStoppingTheOldOnes(t *testing.T) {
	h := newHarness(t, "FAKE_OLD=old1")
	if output, err := h.run("deploy.sh", "v1"); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	log := h.dockerCalls()
	assertOrder(t, log, "--no-recreate --wait --wait-timeout 600 --scale catalog-pricing-service=2 catalog-pricing-service",
		"stop -t 30 old1", "rm old1")
	assertOrder(t, log, "--scale catalog-pricing-service=2", "--scale api-gateway=2")
}

func TestAnUnhealthyNewInstanceLeavesTheOldOnesRunning(t *testing.T) {
	h := newHarness(t, "FAKE_OLD=old1", "FAKE_UNHEALTHY=inventory-warehouse-service")
	output, err := h.run("deploy.sh", "v1")
	if err == nil {
		t.Fatalf("the deploy must fail:\n%s", output)
	}
	log := h.dockerCalls()
	after := log[strings.Index(log, "--scale inventory-warehouse-service=2"):]
	if strings.Contains(after, "stop -t 30") {
		t.Fatalf("old instances were stopped although the new ones never became healthy:\n%s", after)
	}
}
