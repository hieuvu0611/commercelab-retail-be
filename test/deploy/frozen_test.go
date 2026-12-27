package deploy_test

import (
	"path/filepath"
	"strings"
	"testing"
)

const dockerWithFrozenContainers = `#!/bin/sh
case "$1" in
  ps) printf 'gateway-1\ngateway-2\norders-1\npayments-1\nredis-1\n' ;;
  inspect)
    for id in "$@"; do :; done
    state=healthy
    [ ! -f "$FAKE_DIR/starting-$id" ] || state=starting
    case "$id" in
      redis-1) echo "redis $state CMD redis-cli ping" ;;
      *) echo "${id%-*} $state CMD wget -qO- http://localhost:8080/ready" ;;
    esac ;;
  exec)
    echo "$*" >> "$FAKE_LOG"
    [ ! -f "$FAKE_DIR/blip-$2" ] || { rm "$FAKE_DIR/blip-$2"; exit 1; }
    [ ! -f "$FAKE_DIR/frozen-$2" ] ;;
  restart) echo "$*" >> "$FAKE_LOG" ;;
esac
`

func newFrozenHarness(t *testing.T, marks ...string) *harness {
	t.Helper()
	h := newHarness(t, "FROZEN_PROBE_DELAY_SECONDS=0")
	h.env = append(h.env, "FAKE_DIR="+h.dir)
	write(t, filepath.Join(h.dir, "docker"), dockerWithFrozenContainers, 0o755)
	write(t, filepath.Join(h.dir, "pgrep"), "#!/bin/sh\n[ -f \"$FAKE_DIR/deploying\" ]\n", 0o755)
	for _, mark := range marks {
		write(t, filepath.Join(h.dir, mark), "", 0o644)
	}
	return h
}

func (h *harness) restarted() []string {
	var ids []string
	for call := range strings.Lines(h.dockerCalls()) {
		if strings.HasPrefix(call, "restart ") {
			fields := strings.Fields(call)
			ids = append(ids, fields[len(fields)-1])
		}
	}
	return ids
}

func TestOnlyAFrozenServiceIsRestarted(t *testing.T) {
	cases := map[string]struct {
		marks []string
		want  string
	}{
		"nothing is frozen":                     {nil, ""},
		"one instance is frozen":                {[]string{"frozen-gateway-2"}, "gateway-2"},
		"a single missed answer":                {[]string{"blip-orders-1"}, ""},
		"a container that is still starting":    {[]string{"frozen-orders-1", "starting-orders-1"}, ""},
		"a release is being changed":            {[]string{"frozen-orders-1", "deploying"}, ""},
		"most services are silent all together": {[]string{"frozen-gateway-1", "frozen-orders-1", "frozen-payments-1"}, ""},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			h := newFrozenHarness(t, test.marks...)
			output, err := h.run("restart-frozen.sh")
			if got := strings.Join(h.restarted(), " "); got != test.want {
				t.Fatalf("restarted %q, want %q\n%s", got, test.want, output)
			}
			if silent := strings.HasPrefix(name, "most"); silent != (err != nil) {
				t.Fatalf("unexpected exit: %v\n%s", err, output)
			}
		})
	}
}

func TestTheLivenessProbeDoesNotDependOnDataStores(t *testing.T) {
	h := newFrozenHarness(t)
	if output, err := h.run("restart-frozen.sh"); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	calls := h.dockerCalls()
	if !strings.Contains(calls, "http://localhost:8080/health") || strings.Contains(calls, "/ready") || strings.Contains(calls, "redis-1") {
		t.Fatalf("probes:\n%s", calls)
	}
}
