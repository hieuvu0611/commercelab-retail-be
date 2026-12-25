package db

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const poolDSN = "postgres://u:p@127.0.0.1:1/db?search_path=orders"

func TestPoolSizeComesFromTheEnvironment(t *testing.T) {
	cfg, err := poolConfig(poolDSN)
	if err != nil || cfg.MaxConns != defaultMaxConns || cfg.MinConns != defaultMinConns {
		t.Fatalf("defaults = %d/%d, %v", cfg.MaxConns, cfg.MinConns, err)
	}
	t.Setenv(MaxConnsEnvVar, "9")
	t.Setenv(MinConnsEnvVar, "3")
	cfg, err = poolConfig(poolDSN)
	if err != nil || cfg.MaxConns != 9 || cfg.MinConns != 3 {
		t.Fatalf("configured = %d/%d, %v", cfg.MaxConns, cfg.MinConns, err)
	}
}

func TestPoolSizeRejectsUnusableValues(t *testing.T) {
	for _, values := range [][2]string{{"1", ""}, {"many", ""}, {"4", "5"}, {"4", "-1"}} {
		t.Setenv(MaxConnsEnvVar, values[0])
		t.Setenv(MinConnsEnvVar, values[1])
		if _, err := poolConfig(poolDSN); err == nil {
			t.Errorf("accepted max=%q min=%q", values[0], values[1])
		}
	}
}

func TestDefaultPoolsFitPostgresWhenEveryReplicaConnects(t *testing.T) {
	const reservedForSuperuserAndOperators = 8
	manifest, err := os.ReadFile("../../k8s/deployments.yaml")
	if err != nil {
		t.Fatal(err)
	}
	replicas := regexp.MustCompile(`(?m)^  replicas:\s*(\d+)`)
	surge := regexp.MustCompile(`maxSurge:\s*(\d+)`)
	autoscalers, err := os.ReadFile("../../k8s/hpa.yaml")
	if err != nil {
		t.Fatal(err)
	}
	ceilings := map[string]int{}
	target := regexp.MustCompile(`scaleTargetRef:(?:\n\s+\w+:[^\n]+)*?\n\s+name:\s*(\S+)`)
	ceiling := regexp.MustCompile(`maxReplicas:\s*(\d+)`)
	for _, document := range strings.Split(string(autoscalers), "\n---") {
		if name, limit := target.FindStringSubmatch(document), ceiling.FindStringSubmatch(document); name != nil && limit != nil {
			ceilings[name[1]], _ = strconv.Atoi(limit[1])
		}
	}
	deploymentName := regexp.MustCompile(`(?m)^  name:\s*(\S+)`)
	pods, podsWithoutSurge := 0, 0
	for _, document := range strings.Split(string(manifest), "\n---") {
		if !strings.Contains(document, "DATABASE_URL_") || !replicas.MatchString(document) {
			continue
		}
		count, _ := strconv.Atoi(replicas.FindStringSubmatch(document)[1])
		if name := deploymentName.FindStringSubmatch(document); name != nil && ceilings[name[1]] > count {
			count = ceilings[name[1]]
		}
		podsWithoutSurge++
		pods += count
		if match := surge.FindStringSubmatch(document); match != nil {
			extra, _ := strconv.Atoi(match[1])
			pods += extra
		}
	}
	if podsWithoutSurge == 0 {
		t.Fatal("no Postgres deployment found")
	}
	const managedPostgresMaxConnections = 100
	if used := pods * defaultMaxConns; used > managedPostgresMaxConnections-reservedForSuperuserAndOperators {
		t.Errorf("a full rollout opens %d connections, above max_connections=%d", used, managedPostgresMaxConnections)
	}
	const composeMaxConnections = 60
	if used := podsWithoutSurge * defaultMaxConns; used > composeMaxConnections-reservedForSuperuserAndOperators {
		t.Errorf("the compose stack opens %d connections, above max_connections=%d", used, composeMaxConnections)
	}
}
