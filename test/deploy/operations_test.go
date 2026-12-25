package deploy_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const watchedDocker = `#!/bin/sh
case "$1" in
  ps) for a in "$@"; do case "$a" in label=com.docker.compose.service=*) echo "id-${a##*=}" ;; esac; done ;;
  inspect) echo "running ${FAKE_RESTARTS:-0} healthy" ;;
  exec)
    service="${2#id-}"
    for url in "$@"; do :; done
    case "$url" in
      */ready) [ ! -f "$FAKE_DIR/notready-$service" ] ;;
      *)
        echo 'commercelab_service_up{service="x"} 1'
        for schema in iam inventory orders payments fulfillment; do
          echo "commercelab_outbox_pending_rows{table=\"$schema.outbox_events\"} 0"
        done
        cat "$FAKE_DIR/metrics-$service" 2>/dev/null || true ;;
    esac ;;
esac
`

const fakeWebhook = `#!/bin/sh
body="$(cat)"
[ ! -f "$FAKE_DIR/webhook-down" ] || exit 22
printf '%s\n' "$body" >> "$FAKE_DIR/sent"
`

const fakeOpenssl = `#!/bin/sh
case "$1" in
  s_client) echo certificate ;;
  x509) case "$*" in *-checkend*) true ;; *) cat ;; esac ;;
esac
`

func newWatchHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	backups := filepath.Join(h.dir, "backups", "20260101T000000Z")
	if err := os.MkdirAll(backups, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(backups, "manifest"), "createdEpoch="+strconv.FormatInt(time.Now().Unix(), 10)+"\n", 0o644)
	write(t, filepath.Join(h.dir, "meminfo"), "MemTotal: 1000 kB\nMemAvailable: 600 kB\n", 0o644)
	write(t, filepath.Join(h.dir, "docker"), watchedDocker, 0o755)
	write(t, filepath.Join(h.dir, "curl"), fakeWebhook, 0o755)
	write(t, filepath.Join(h.dir, "openssl"), fakeOpenssl, 0o755)
	write(t, filepath.Join(h.dir, "prod.env"), "ALERT_WEBHOOK_URL=https://hooks.acme.io/x\nBACKUP_DIR="+filepath.Dir(backups)+
		"\nALERT_DISK_PERCENT=101\nSHOP_DOMAIN=shop.acme.io\n", 0o600)
	h.env = append(h.env, "FAKE_DIR="+h.dir, "ALERT_MEMINFO_FILE="+filepath.Join(h.dir, "meminfo"))
	return h
}

func (h *harness) watch(t *testing.T) []string {
	t.Helper()
	sent := filepath.Join(h.dir, "sent")
	_ = os.Remove(sent)
	output, err := h.run("alert-watch.sh")
	if err != nil {
		t.Fatalf("alert-watch: %v\n%s", err, output)
	}
	raw, err := os.ReadFile(sent)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

func assertNotifications(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("notifications = %v, want %v", got, want)
	}
	for _, fragment := range want {
		if !strings.Contains(strings.Join(got, "\n"), fragment) {
			t.Fatalf("notifications = %v, missing %q", got, fragment)
		}
	}
}

func TestAlertsAreSentOnceAndFollowedByARecovery(t *testing.T) {
	h := newWatchHarness(t)
	assertNotifications(t, h.watch(t))

	metrics := filepath.Join(h.dir, "metrics-notification-service")
	write(t, metrics, `commercelab_event_dead_letter_pending{group="mail"} 2`+"\n"+
		`commercelab_event_consumer_lag{group="mail",partition="0",topic="t"} 1e+06`+"\n", 0o644)
	write(t, filepath.Join(h.dir, "notready-payment-service"), "", 0o644)
	assertNotifications(t, h.watch(t), `"firing","alert":"dead-letter:mail"`, `"firing","alert":"consumer-lag:mail"`)
	assertNotifications(t, h.watch(t), `"firing","alert":"ready:payment-service"`)
	assertNotifications(t, h.watch(t))

	if err := os.Remove(metrics); err != nil {
		t.Fatal(err)
	}
	assertNotifications(t, h.watch(t))

	write(t, metrics, `commercelab_event_dead_letter_pending{group="mail"} 0`+"\n"+
		`commercelab_event_consumer_lag{group="mail",partition="0",topic="t"} 0`+"\n", 0o644)
	if err := os.Remove(filepath.Join(h.dir, "notready-payment-service")); err != nil {
		t.Fatal(err)
	}
	assertNotifications(t, h.watch(t), `"resolved","alert":"dead-letter:mail"`, `"resolved","alert":"consumer-lag:mail"`,
		`"resolved","alert":"ready:payment-service"`)
}

func TestAnUndeliveredAlertIsSentAgain(t *testing.T) {
	h := newWatchHarness(t)
	write(t, filepath.Join(h.dir, "meminfo"), "MemTotal: 1000 kB\nMemAvailable: 10 kB\n", 0o644)
	write(t, filepath.Join(h.dir, "webhook-down"), "", 0o644)
	if output, err := h.run("alert-watch.sh"); err == nil {
		t.Fatalf("a failed delivery must exit non-zero:\n%s", output)
	}
	if err := os.Remove(filepath.Join(h.dir, "webhook-down")); err != nil {
		t.Fatal(err)
	}
	assertNotifications(t, h.watch(t), `"firing","alert":"memory"`)
	if output, err := h.run("alert-watch.sh", "--test"); err != nil {
		t.Fatalf("test alert: %v\n%s", err, output)
	}
}

func TestRestartedContainersRaiseAnAlert(t *testing.T) {
	h := newWatchHarness(t)
	assertNotifications(t, h.watch(t))
	h.env = append(h.env, "FAKE_RESTARTS=2")
	got := h.watch(t)
	if !strings.Contains(strings.Join(got, "\n"), `"alert":"restart:api-gateway"`) {
		t.Fatalf("notifications = %v", got)
	}
}

func TestSecretRotationKeepsBothValuesUntilItIsFinished(t *testing.T) {
	h := newHarness(t)
	envFile := filepath.Join(h.dir, "prod.env")
	old := strings.Repeat("a", 64)
	write(t, envFile, "API_DOMAIN=api.acme.io\nINTERNAL_SERVICE_TOKEN="+old+"\n", 0o600)
	write(t, filepath.Join(h.dir, "state-current"), "", 0o600)
	if err := os.MkdirAll(filepath.Join(h.dir, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(h.dir, "state", "current"), "IMAGE_TAG=v1\nFRONTEND_TAG=v1\n", 0o644)
	values := func() (string, string) {
		raw, err := os.ReadFile(envFile)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]string{}
		for _, line := range strings.Split(string(raw), "\n") {
			name, value, _ := strings.Cut(line, "=")
			found[name] = value
		}
		return found["INTERNAL_SERVICE_TOKEN"], found["INTERNAL_SERVICE_TOKEN_PREVIOUS"]
	}
	rotate := func(action string) {
		if output, err := h.run("rotate-secret.sh", "INTERNAL_SERVICE_TOKEN", action); err != nil {
			t.Fatalf("%s: %v\n%s", action, err, output)
		}
	}

	if output, err := h.run("rotate-secret.sh", "INTERNAL_SERVICE_TOKEN", "activate"); err == nil {
		t.Fatalf("activate without prepare must fail:\n%s", output)
	}
	rotate("prepare")
	current, next := values()
	if current != old || len(next) != 64 || next == old {
		t.Fatalf("prepare: %q %q", current, next)
	}
	rotate("activate")
	if current, previous := values(); current != next || previous != old {
		t.Fatalf("activate: %q %q", current, previous)
	}
	rotate("finish")
	if current, previous := values(); current != next || previous != "" {
		t.Fatalf("finish: %q %q", current, previous)
	}
	info, err := os.Stat(envFile)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("env file mode: %v %v", info.Mode(), err)
	}
	assertOrder(t, h.dockerCalls(), "up -d --no-build --no-deps --wait --wait-timeout 300 iam-auth-service", "backoffice-support-service")
}

func TestRetentionDeletesOnlyWhenAskedTo(t *testing.T) {
	h := newHarness(t)
	write(t, filepath.Join(h.dir, "docker"), `#!/bin/sh
echo "$*" >> "$FAKE_LOG"
case "$1" in ps) echo cid-postgres ;; exec) echo 0 ;; esac
`, 0o755)
	if output, err := h.run("retention.sh"); err != nil {
		t.Fatalf("dry run: %v\n%s", err, output)
	}
	if strings.Contains(h.dockerCalls(), "DELETE") {
		t.Fatalf("a dry run deleted rows:\n%s", h.dockerCalls())
	}
	if output, err := h.run("retention.sh", "--apply"); err != nil {
		t.Fatalf("apply: %v\n%s", err, output)
	}
	calls := h.dockerCalls()
	for _, kept := range []string{"ledger", "payments.webhook_events", "carrier_events", "audit", "stock_movements", "DELETE FROM orders.orders "} {
		if strings.Contains(calls, kept) {
			t.Fatalf("retention must never touch %s", kept)
		}
	}
	h.env = append(h.env, "RETENTION_OUTBOX_DAYS=1")
	if output, err := h.run("retention.sh", "--apply"); err == nil {
		t.Fatalf("an age below the minimum must be refused:\n%s", output)
	}
}

func TestAbortingAnActivatedKeyResealsBeforeDroppingIt(t *testing.T) {
	h := newHarness(t)
	envFile := filepath.Join(h.dir, "prod.env")
	old := strings.Repeat("a", 64)
	write(t, envFile, "API_DOMAIN=api.acme.io\nMFA_ENCRYPTION_KEY="+old+"\nJWT_REFRESH_SECRET="+strings.Repeat("b", 64)+"\n", 0o600)
	write(t, filepath.Join(h.dir, "docker"), `#!/bin/sh
echo "$*" >> "$FAKE_LOG"
case "$*" in *mfa-reseal*) [ ! -f "$FAKE_DIR/reseal-fails" ] || exit 1 ;; esac
`, 0o755)
	h.env = append(h.env, "FAKE_DIR="+h.dir)
	if err := os.MkdirAll(filepath.Join(h.dir, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(h.dir, "state", "current"), "IMAGE_TAG=v1\nFRONTEND_TAG=v1\n", 0o644)
	rotate := func(secret string, args ...string) string {
		output, err := h.run("rotate-secret.sh", append([]string{secret}, args...)...)
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", secret, args, err, output)
		}
		return output
	}
	environment := func() string {
		raw, err := os.ReadFile(envFile)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	for _, action := range []string{"prepare", "activate", "abort"} {
		rotate("MFA_ENCRYPTION_KEY", action)
	}
	both := environment()
	write(t, filepath.Join(h.dir, "reseal-fails"), "", 0o644)
	if output, err := h.run("rotate-secret.sh", "MFA_ENCRYPTION_KEY", "abort"); err == nil {
		t.Fatalf("abort must stop when resealing fails:\n%s", output)
	}
	if environment() != both {
		t.Fatalf("a failed reseal must keep both keys:\n%s", environment())
	}
	if err := os.Remove(filepath.Join(h.dir, "reseal-fails")); err != nil {
		t.Fatal(err)
	}
	rotate("MFA_ENCRYPTION_KEY", "abort")
	if got := environment(); !strings.Contains(got, "MFA_ENCRYPTION_KEY="+old+"\n") || !strings.Contains(got, "MFA_ENCRYPTION_KEY_PREVIOUS=\n") {
		t.Fatalf("after abort:\n%s", got)
	}
	assertOrder(t, h.dockerCalls(), "mfa-reseal", "mfa-reseal", "up -d")

	for _, action := range []string{"prepare", "activate", "abort"} {
		rotate("JWT_REFRESH_SECRET", action)
	}
	if output, err := h.run("rotate-secret.sh", "JWT_REFRESH_SECRET", "abort"); err == nil {
		t.Fatalf("a secret that signed sessions must wait out the overlap:\n%s", output)
	}
	rotate("JWT_REFRESH_SECRET", "abort", "--force")
	rotate("JWT_REFRESH_SECRET", "prepare")
	rotate("JWT_REFRESH_SECRET", "abort")
}

func TestAStuckWatcherIsReported(t *testing.T) {
	h := newWatchHarness(t)
	lock := filepath.Join(h.dir, "state", "alerts", "lock")
	if err := os.MkdirAll(lock, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(lock, "owner"), strconv.Itoa(os.Getpid())+" 1000\n", 0o644)
	output, err := h.run("alert-watch.sh")
	sent, readErr := os.ReadFile(filepath.Join(h.dir, "sent"))
	if err == nil || readErr != nil || !strings.Contains(string(sent), `"alert":"watcher-stuck"`) {
		t.Fatalf("stuck watcher not reported: %v %v\n%s%s", err, readErr, output, sent)
	}
	if err := os.RemoveAll(lock); err != nil {
		t.Fatal(err)
	}
	assertNotifications(t, h.watch(t), `"resolved","alert":"watcher-stuck"`)
}
