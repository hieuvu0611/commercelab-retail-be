package outbox

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestEveryEventingServiceHasABrokerAddressInCompose(t *testing.T) {
	compose, err := os.ReadFile("../../docker-compose.yml")
	if err != nil {
		t.Fatalf("read compose file: %v", err)
	}
	usesEvents := regexp.MustCompile(`eventconsumer\.Run\(|outbox\.Start\(`)
	sources, err := filepath.Glob("../../services/*/cmd/*.go")
	if err != nil {
		t.Fatalf("list service sources: %v", err)
	}
	checked := map[string]bool{}
	for _, source := range sources {
		if strings.HasSuffix(source, "_test.go") {
			continue
		}
		code, err := os.ReadFile(source)
		if err != nil {
			t.Fatalf("read %s: %v", source, err)
		}
		service := filepath.Base(filepath.Dir(filepath.Dir(source)))
		if checked[service] || !usesEvents.Match(code) {
			continue
		}
		checked[service] = true
		block := composeBlock(string(compose), service)
		if block != "" && !strings.Contains(block, "REDPANDA_BROKERS:") {
			t.Errorf("%s publishes or consumes events but has no REDPANDA_BROKERS in docker-compose.yml", service)
		}
	}
	if len(checked) == 0 {
		t.Fatal("no eventing service found")
	}
}

func composeBlock(compose, service string) string {
	_, rest, found := strings.Cut(compose, "\n  "+service+":\n")
	if !found {
		return ""
	}
	if end := regexp.MustCompile(`\n  [a-z]`).FindStringIndex(rest); end != nil {
		return rest[:end[0]]
	}
	return rest
}
