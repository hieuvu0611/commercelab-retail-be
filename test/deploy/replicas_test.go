package deploy_test

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestTheMonitorExpectsTheReplicasThatAreDeployed(t *testing.T) {
	raw, err := os.ReadFile("../../docker-compose.prod.yml")
	if err != nil {
		t.Fatal(err)
	}
	compose := string(raw)
	serviceName := regexp.MustCompile(`^  ([a-z-]+):$`)
	replicas := regexp.MustCompile(`^      replicas: (\d+)$`)
	var service string
	var deployed []string
	for line := range strings.Lines(compose) {
		line = strings.TrimRight(line, "\n")
		if match := serviceName.FindStringSubmatch(line); match != nil {
			service = match[1]
		}
		if match := replicas.FindStringSubmatch(line); match != nil {
			deployed = append(deployed, service+"="+match[1])
		}
	}
	setting := regexp.MustCompile(`MONITOR_EXPECTED_INSTANCES: "([^"]+)"`).FindStringSubmatch(compose)
	if setting == nil {
		t.Fatal("MONITOR_EXPECTED_INSTANCES is not set")
	}
	expected := strings.Split(setting[1], ",")
	slices.Sort(expected)
	slices.Sort(deployed)
	if !slices.Equal(expected, deployed) {
		t.Fatalf("the monitor expects %v but %v is deployed", expected, deployed)
	}
}
