package k8s

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

type manifestDoc struct {
	file       string
	apiVersion string
	kind       string
	name       string
	raw        string
}

func splitYAMLDocs(t *testing.T, filename string) []manifestDoc {
	t.Helper()
	raw, err := os.ReadFile(filename)
	if err != nil {
		t.Fatalf("read %s: %v", filename, err)
	}
	parts := regexp.MustCompile(`(?m)^---\s*$`).Split(string(raw), -1)
	var docs []manifestDoc
	apiRe := regexp.MustCompile(`(?m)^apiVersion:\s*(\S+)`)
	kindRe := regexp.MustCompile(`(?m)^kind:\s*(\S+)`)
	nameRe := regexp.MustCompile(`(?m)^metadata:\s*\n(?:\s+[^\n]+\n)*?\s+name:\s*(\S+)`)

	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		doc := manifestDoc{file: filepath.Base(filename), raw: trimmed}
		if m := apiRe.FindStringSubmatch(trimmed); len(m) == 2 {
			doc.apiVersion = m[1]
		}
		if m := kindRe.FindStringSubmatch(trimmed); len(m) == 2 {
			doc.kind = m[1]
		}
		if m := nameRe.FindStringSubmatch(trimmed); len(m) == 2 {
			doc.name = m[1]
		}
		docs = append(docs, doc)
	}
	return docs
}

var expectedServices = map[string]string{
	"api-gateway":                   "8080",
	"catalog-pricing-service":       "8081",
	"inventory-warehouse-service":   "8082",
	"order-checkout-service":        "8083",
	"payment-service":               "8084",
	"fulfillment-shipping-service":  "8085",
	"ledger-reconciliation-service": "8086",
	"iam-auth-service":              "8087",
	"backoffice-support-service":    "8088",
	"notification-service":          "8089",
}

func TestAllTenMicroservicesHaveHardenedDeploymentsAndServices(t *testing.T) {
	deployDocs := splitYAMLDocs(t, "deployments.yaml")
	svcDocs := splitYAMLDocs(t, "services.yaml")

	deployments := make(map[string]manifestDoc)
	for _, doc := range deployDocs {
		if doc.kind == "Deployment" {
			deployments[doc.name] = doc
		}
	}
	services := make(map[string]manifestDoc)
	for _, doc := range svcDocs {
		if doc.kind == "Service" {
			services[doc.name] = doc
		}
	}

	if len(deployments) != len(expectedServices) {
		t.Fatalf("deployments count = %d, want %d", len(deployments), len(expectedServices))
	}
	if len(services) != len(expectedServices) {
		t.Fatalf("services count = %d, want %d", len(services), len(expectedServices))
	}

	for svc, port := range expectedServices {
		d, ok := deployments[svc]
		if !ok {
			t.Fatalf("missing Deployment for %s", svc)
		}
		requiredSnippets := []string{
			"livenessProbe:",
			"readinessProbe:",
			"path: /health",
			"requests:",
			"limits:",
			"runAsNonRoot: true",
			"runAsUser: 10001",
			"allowPrivilegeEscalation: false",
			"readOnlyRootFilesystem: true",
			"terminationGracePeriodSeconds: 30",
			`prometheus.io/scrape: "true"`,
			`prometheus.io/path: "/metrics"`,
			`prometheus.io/port: "` + port + `"`,
		}
		for _, want := range requiredSnippets {
			if !strings.Contains(d.raw, want) {
				t.Errorf("Deployment %s missing %q", svc, want)
			}
		}

		s, ok := services[svc]
		if !ok {
			t.Fatalf("missing Service for %s", svc)
		}
		if !strings.Contains(s.raw, "port: "+port) || !strings.Contains(s.raw, "targetPort: "+port) {
			t.Errorf("Service %s missing port %s", svc, port)
		}
	}
}

func TestCorePlatformManifestsAndKustomization(t *testing.T) {
	kustRaw, err := os.ReadFile("kustomization.yaml")
	if err != nil {
		t.Fatalf("read kustomization.yaml: %v", err)
	}
	kust := string(kustRaw)
	requiredResources := []string{
		"namespace.yaml",
		"resource-quota.yaml",
		"configmap.yaml",
		"network-policies.yaml",
		"deployments.yaml",
		"services.yaml",
		"hpa.yaml",
	}
	for _, res := range requiredResources {
		if !strings.Contains(kust, "- "+res) {
			t.Errorf("kustomization.yaml missing resource %s", res)
		}
	}
	if strings.Contains(kust, "secrets.example.yaml") {
		t.Errorf("kustomization.yaml must not include secrets.example.yaml")
	}

	var (
		hasNamespace     bool
		hasResourceQuota bool
		hasLimitRange    bool
		hasConfigMap     bool
		hasDefaultDeny   bool
		hasInfraEgress   bool
		hpaTargets       = make(map[string]bool)
	)

	for _, file := range requiredResources {
		for _, doc := range splitYAMLDocs(t, file) {
			switch doc.kind {
			case "Namespace":
				if doc.name == "commercelab-retail" && strings.Contains(doc.raw, "pod-security.kubernetes.io/enforce:") {
					hasNamespace = true
				}
			case "ResourceQuota":
				hasResourceQuota = true
			case "LimitRange":
				hasLimitRange = true
			case "ConfigMap":
				if strings.Contains(doc.raw, "OTEL_EXPORTER_OTLP_ENDPOINT:") {
					hasConfigMap = true
				}
			case "NetworkPolicy":
				if doc.name == "default-deny-ingress" && strings.Contains(doc.raw, "podSelector: {}") && strings.Contains(doc.raw, "- Ingress") {
					hasDefaultDeny = true
				}
				if doc.name == "allow-infra-and-observability-egress" && strings.Contains(doc.raw, "commercelab-infra") && strings.Contains(doc.raw, "port: 5432") {
					hasInfraEgress = true
				}
			case "HorizontalPodAutoscaler":
				if doc.apiVersion != "autoscaling/v2" {
					t.Errorf("HPA %s apiVersion = %q, want autoscaling/v2", doc.name, doc.apiVersion)
				}
				for _, target := range []string{"api-gateway", "catalog-pricing-service", "order-checkout-service"} {
					if strings.Contains(doc.raw, "name: "+target) {
						hpaTargets[target] = true
					}
				}
			}
		}
	}

	if !hasNamespace {
		t.Errorf("missing hardened Namespace commercelab-retail")
	}
	if !hasResourceQuota || !hasLimitRange {
		t.Errorf("missing ResourceQuota (%v) or LimitRange (%v)", hasResourceQuota, hasLimitRange)
	}
	if !hasConfigMap {
		t.Errorf("missing ConfigMap with OTEL_EXPORTER_OTLP_ENDPOINT")
	}
	if !hasDefaultDeny {
		t.Errorf("missing default-deny-ingress NetworkPolicy")
	}
	if !hasInfraEgress {
		t.Errorf("missing allow-infra-and-observability-egress NetworkPolicy")
	}
	for _, target := range []string{"api-gateway", "catalog-pricing-service", "order-checkout-service"} {
		if !hpaTargets[target] {
			t.Errorf("missing autoscaling/v2 HPA targeting %s", target)
		}
	}
}

func TestNoSecretsCommittedInConfigMapOrDeployments(t *testing.T) {
	forbiddenPatterns := []*regexp.Regexp{
		regexp.MustCompile(`(?i)postgres://[^@\s]+:[^@\s]+@`),
		regexp.MustCompile(`(?i)mongodb://[^@\s]+:[^@\s]+@`),
		regexp.MustCompile(`(?i)password\s*:\s*["']?[^"'\s]+`),
		regexp.MustCompile(`(?i)(iam_secret|order_secret|payment_secret|pricing_secret|inventory_secret|fulfillment_secret|ledger_secret|support_secret|notify_secret|mongo_password|postgres_password)`),
		regexp.MustCompile(`REPLACE_WITH_`),
	}

	for _, file := range []string{"configmap.yaml", "deployments.yaml"} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		text := string(raw)
		for _, re := range forbiddenPatterns {
			if match := re.FindString(text); match != "" {
				t.Errorf("%s contains forbidden secret-like literal %q", file, match)
			}
		}
	}
}

func TestResourceQuotaCoversAutoscalerCeilingPlusSurge(t *testing.T) {
	replicasRe := regexp.MustCompile(`(?m)^  replicas:\s*(\d+)`)
	surgeRe := regexp.MustCompile(`maxSurge:\s*(\d+)`)
	limitsRe := regexp.MustCompile(`limits:\s*\n\s+cpu:\s*(\d+)m\s*\n\s+memory:\s*(\d+)Mi`)
	targetRe := regexp.MustCompile(`scaleTargetRef:(?:\n\s+\w+:[^\n]+)*?\n\s+name:\s*(\S+)`)
	ceilingRe := regexp.MustCompile(`maxReplicas:\s*(\d+)`)

	number := func(re *regexp.Regexp, raw string, group int) int {
		match := re.FindStringSubmatch(raw)
		if match == nil {
			t.Fatalf("%s not found in:\n%s", re, raw)
		}
		value, err := strconv.Atoi(match[group])
		if err != nil {
			t.Fatal(err)
		}
		return value
	}

	ceilings := map[string]int{}
	for _, doc := range splitYAMLDocs(t, "hpa.yaml") {
		ceilings[targetRe.FindStringSubmatch(doc.raw)[1]] = number(ceilingRe, doc.raw, 1)
	}
	var pods, cpu, memory int
	for _, doc := range splitYAMLDocs(t, "deployments.yaml") {
		replicas, ok := ceilings[doc.name]
		if !ok {
			replicas = number(replicasRe, doc.raw, 1)
		}
		replicas += number(surgeRe, doc.raw, 1)
		pods += replicas
		cpu += replicas * number(limitsRe, doc.raw, 1)
		memory += replicas * number(limitsRe, doc.raw, 2)
	}

	var quota string
	for _, doc := range splitYAMLDocs(t, "resource-quota.yaml") {
		if doc.kind == "ResourceQuota" {
			quota = doc.raw
		}
	}
	allowedPods := number(regexp.MustCompile(`pods:\s*"(\d+)"`), quota, 1)
	allowedCPU := number(regexp.MustCompile(`limits\.cpu:\s*"(\d+)"`), quota, 1) * 1000
	allowedMemory := number(regexp.MustCompile(`limits\.memory:\s*(\d+)Gi`), quota, 1) * 1024
	if pods > allowedPods || cpu > allowedCPU || memory > allowedMemory {
		t.Fatalf("a full rollout needs %d pods, %dm CPU, %dMi; quota allows %d pods, %dm, %dMi",
			pods, cpu, memory, allowedPods, allowedCPU, allowedMemory)
	}
}

var requiredPeerCalls = map[string][]string{
	"catalog-pricing-service":      {"inventory-warehouse-service", "order-checkout-service", "iam-auth-service"},
	"inventory-warehouse-service":  {"fulfillment-shipping-service"},
	"order-checkout-service":       {"iam-auth-service", "catalog-pricing-service", "inventory-warehouse-service", "payment-service", "fulfillment-shipping-service"},
	"payment-service":              {"order-checkout-service"},
	"fulfillment-shipping-service": {"inventory-warehouse-service"},
	"notification-service":         {"order-checkout-service", "iam-auth-service", "backoffice-support-service", "inventory-warehouse-service"},
	"backoffice-support-service":   {"order-checkout-service", "payment-service", "inventory-warehouse-service", "fulfillment-shipping-service", "iam-auth-service", "catalog-pricing-service", "ledger-reconciliation-service", "notification-service"},
}

var (
	listedPortRe = regexp.MustCompile(`(?m)^\s+port:\s*(\d+)`)
	listItemRe   = regexp.MustCompile(`(?m)^\s+- ([a-z-]+-(?:service|gateway))\s*$`)
)

func listedPorts(section string) map[string]bool {
	ports := map[string]bool{}
	for _, match := range listedPortRe.FindAllStringSubmatch(section, -1) {
		ports[match[1]] = true
	}
	return ports
}

func selectorMatches(selector, app string, internal map[string]bool) bool {
	switch {
	case strings.Contains(selector, "podSelector: {}"):
		return true
	case strings.Contains(selector, "tier: internal"):
		return internal[app]
	case strings.Contains(selector, "app: "+app+"\n"):
		return true
	}
	for _, item := range listItemRe.FindAllStringSubmatch(selector, -1) {
		if item[1] == app {
			return true
		}
	}
	return false
}

func TestNetworkPoliciesAllowEveryServiceCall(t *testing.T) {
	internal := map[string]bool{}
	for _, doc := range splitYAMLDocs(t, "deployments.yaml") {
		if doc.kind == "Deployment" && strings.Contains(doc.raw, "tier: internal") {
			internal[doc.name] = true
		}
	}
	policies := splitYAMLDocs(t, "network-policies.yaml")

	for caller, callees := range requiredPeerCalls {
		for _, callee := range callees {
			port := expectedServices[callee]
			var egress, ingress bool
			for _, doc := range policies {
				if doc.name == "allow-intra-namespace-egress" && listedPorts(doc.raw)[port] {
					egress = true
				}
				selector, rules, found := strings.Cut(doc.raw, "\n  ingress:")
				if !found || !selectorMatches(selector+"\n", callee, internal) {
					continue
				}
				from, ports, hasPorts := strings.Cut(rules, "\n      ports:")
				if !hasPorts || strings.Contains(from, "namespaceSelector") {
					continue
				}
				if strings.Contains(from, "from:") && !selectorMatches(from+"\n", caller, internal) {
					continue
				}
				if listedPorts(ports)[port] {
					ingress = true
				}
			}
			if !egress || !ingress {
				t.Errorf("%s -> %s:%s egress allowed=%v ingress allowed=%v", caller, callee, port, egress, ingress)
			}
		}
	}
}

func blockScalar(t *testing.T, raw, key string) string {
	t.Helper()
	_, after, found := strings.Cut(raw, "\n  "+key+": |\n")
	if !found {
		t.Fatalf("ConfigMap has no %s", key)
	}
	var lines []string
	for _, line := range strings.Split(after, "\n") {
		if line != "" && !strings.HasPrefix(line, "    ") {
			break
		}
		lines = append(lines, strings.TrimPrefix(line, "    "))
	}
	return strings.Join(lines, "\n")
}

func TestPrometheusLoadsAlertRulesThatUseEmittedMetrics(t *testing.T) {
	var config string
	for _, doc := range splitYAMLDocs(t, "../k8s-local-kind/prometheus.yaml") {
		if doc.kind == "ConfigMap" {
			config = doc.raw
		}
	}
	if !strings.Contains(blockScalar(t, config, "prometheus.yml"), "rule_files:\n  - rules.yml") {
		t.Errorf("prometheus.yml does not load rules.yml")
	}
	rules := blockScalar(t, config, "rules.yml")

	for _, alert := range []string{"ServiceDown", "HighServerErrorRate", "SlowResponses", "TracesDropped", "ExceptionCasesOverdue"} {
		if !strings.Contains(rules, "alert: "+alert+"\n") {
			t.Errorf("rules.yml has no alert %s", alert)
		}
	}

	if !strings.Contains(rules, `commercelab_http_request_duration_seconds_bucket{path!~".*/stream"}`) {
		t.Errorf("SlowResponses counts long-lived event streams as slow requests")
	}

	var emitted strings.Builder
	for _, file := range []string{"../pkg/telemetry/metrics.go", "../services/backoffice-support-service/src/modules/observability/observability.service.ts"} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		emitted.Write(raw)
	}
	used := regexp.MustCompile(`commercelab_[a-z0-9_]+`).FindAllString(rules, -1)
	if len(used) == 0 {
		t.Fatal("rules.yml uses no platform metric")
	}
	for _, metric := range used {
		family := regexp.MustCompile(`_(bucket|sum|count)$`).ReplaceAllString(metric, "")
		if !strings.Contains(emitted.String(), "# TYPE "+family+" ") {
			t.Errorf("rules.yml uses %s, which no service emits", metric)
		}
	}
}

func composeServiceBlocks(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile("../docker-compose.yml")
	if err != nil {
		t.Fatalf("read docker-compose.yml: %v", err)
	}
	_, services, found := strings.Cut(string(raw), "\nservices:\n")
	if !found {
		t.Fatal("docker-compose.yml has no services")
	}
	services, _, _ = strings.Cut(services, "\nvolumes:\n")
	headerRe := regexp.MustCompile(`(?m)^  ([a-z0-9-]+):\s*$`)
	headers := headerRe.FindAllStringSubmatchIndex(services, -1)
	blocks := map[string]string{}
	for i, header := range headers {
		end := len(services)
		if i+1 < len(headers) {
			end = headers[i+1][0]
		}
		blocks[services[header[2]:header[3]]] = services[header[0]:end]
	}
	return blocks
}

func TestEveryComposeServiceLimitsItsLogs(t *testing.T) {
	raw, err := os.ReadFile("../docker-compose.yml")
	if err != nil {
		t.Fatalf("read docker-compose.yml: %v", err)
	}
	anchor := "x-logging: &logging\n  driver: json-file\n  options:\n    max-size: 10m\n    max-file: \"3\"\n"
	if !strings.Contains(string(raw), anchor) {
		t.Errorf("docker-compose.yml lacks the x-logging anchor")
	}
	blocks := composeServiceBlocks(t)
	if len(blocks) < len(expectedServices) {
		t.Fatalf("found only %d compose services", len(blocks))
	}
	for name, block := range blocks {
		if !strings.Contains(block, "\n    logging: *logging\n") {
			t.Errorf("service %s has no logging block", name)
		}
	}
}

var serviceRoles = []struct{ variable, role, schema, fallback string }{
	{"IAM_DB_PASSWORD", "iam_svc_user", "iam", "iam_secret"},
	{"PRICING_DB_PASSWORD", "pricing_svc_user", "pricing", "pricing_secret"},
	{"INVENTORY_DB_PASSWORD", "inventory_svc_user", "inventory", "inventory_secret"},
	{"ORDER_DB_PASSWORD", "order_svc_user", "orders", "order_secret"},
	{"PAYMENT_DB_PASSWORD", "payment_svc_user", "payments", "payment_secret"},
	{"FULFILLMENT_DB_PASSWORD", "fulfillment_svc_user", "fulfillment", "fulfillment_secret"},
	{"LEDGER_DB_PASSWORD", "ledger_svc_user", "ledger", "ledger_secret"},
	{"SUPPORT_DB_PASSWORD", "support_svc_user", "support", "support_secret"},
	{"NOTIFY_DB_PASSWORD", "notify_svc_user", "notifications", "notify_secret"},
}

func readText(t *testing.T, filename string) string {
	t.Helper()
	raw, err := os.ReadFile(filename)
	if err != nil {
		t.Fatalf("read %s: %v", filename, err)
	}
	return string(raw)
}

func TestMigrationsRunOnceInTheirOwnJob(t *testing.T) {
	var job string
	for _, doc := range splitYAMLDocs(t, "migrate-job.yaml") {
		if doc.kind == "Job" {
			job = doc.raw
		}
	}
	if job == "" {
		t.Fatal("no migration Job")
	}
	for _, want := range []string{"restartPolicy: Never", "runAsNonRoot: true", "readOnlyRootFilesystem: true", "image: commercelab/db-migrate:local"} {
		if !strings.Contains(job, want) {
			t.Errorf("Job db-migrate missing %q", want)
		}
	}
	for _, dsn := range []string{
		"DATABASE_URL_IAM", "DATABASE_URL_PRICING", "DATABASE_URL_INVENTORY", "DATABASE_URL_ORDERS", "DATABASE_URL_PAYMENTS",
		"DATABASE_URL_FULFILLMENT", "DATABASE_URL_LEDGER", "DATABASE_URL_SUPPORT", "DATABASE_URL_NOTIFICATIONS",
	} {
		if !strings.Contains(job, "key: "+dsn+"\n") {
			t.Errorf("Job db-migrate does not read %s", dsn)
		}
	}
	for _, want := range []string{"generateName: db-migrate-", "ttlSecondsAfterFinished:"} {
		if !strings.Contains(job, want) {
			t.Errorf("Job templates are immutable, so every run needs its own Job: missing %q", want)
		}
	}
	if strings.Contains(readText(t, "kustomization.yaml"), "migrate-job.yaml") {
		t.Errorf("kubectl apply rejects a generated name, so the Job must stay out of kustomization.yaml")
	}
	if regexp.MustCompile(`MIGRATE_ON_START\s+value:\s*"true"`).MatchString(readText(t, "deployments.yaml")) {
		t.Errorf("a deployment still migrates on start")
	}
}

func TestComposeMigratesBeforeServicesStart(t *testing.T) {
	compose := readText(t, "../docker-compose.yml")
	blocks := composeServiceBlocks(t)
	if strings.Contains(compose, `MIGRATE_ON_START: "true"`) {
		t.Errorf("a compose service still migrates on start")
	}
	migrate := blocks["migrate"]
	for _, want := range []string{"dockerfile: Dockerfile.migrate", `profiles: ["app"]`, `restart: "no"`} {
		if !strings.Contains(migrate, want) {
			t.Errorf("compose service migrate missing %q", want)
		}
	}
	gate := "migrate:\n    condition: service_completed_successfully"
	_, anchor, found := strings.Cut(compose, "x-infra-healthy: &infra-healthy\n")
	anchor, _, _ = strings.Cut(anchor, "\nservices:\n")
	if !found || !strings.Contains(anchor, "  "+gate) {
		t.Errorf("x-infra-healthy does not wait for migrate")
	}
	for name := range expectedServices {
		block := blocks[name]
		waits := strings.Contains(block, "*infra-healthy") ||
			strings.Contains(block, "migrate:\n        condition: service_completed_successfully")
		if !waits {
			t.Errorf("compose service %s does not wait for migrate", name)
		}
	}
}

func TestEveryDatabaseRoleHasItsOwnSettablePassword(t *testing.T) {
	script := readText(t, "../scripts/init-postgres-roles.sh")
	compose := readText(t, "../docker-compose.yml")
	integration := readText(t, "../scripts/test-integration.sh")
	staging := readText(t, "../scripts/staging-stack.sh")

	for _, entry := range serviceRoles {
		reference := "${" + entry.variable + ":-" + entry.fallback + "}"
		if !strings.Contains(script, reference) {
			t.Errorf("init-postgres-roles.sh does not read %s", reference)
		}
		for _, want := range []string{"CREATE SCHEMA IF NOT EXISTS " + entry.schema + ";", "CREATE USER " + entry.role + " WITH PASSWORD %L", "GRANT USAGE, CREATE ON SCHEMA " + entry.schema + " TO " + entry.role + ";"} {
			if !strings.Contains(script, want) {
				t.Errorf("init-postgres-roles.sh missing %q", want)
			}
		}
		if !strings.Contains(compose, "postgres://"+entry.role+":"+reference+"@postgres:5432") {
			t.Errorf("docker-compose.yml DSN of %s does not use %s", entry.role, entry.variable)
		}
		if !strings.Contains(compose, "  "+entry.variable+": "+reference+"\n") {
			t.Errorf("docker-compose.yml does not pass %s to postgres", entry.variable)
		}
		if !strings.Contains(integration, reference) {
			t.Errorf("test-integration.sh does not use %s", entry.variable)
		}
		if !strings.Contains(staging, "\n"+entry.variable+"=${"+entry.variable+":-$(openssl rand -hex 16)}\n") {
			t.Errorf("staging-stack.sh does not generate %s", entry.variable)
		}
		if !strings.Contains(staging, reference) {
			t.Errorf("staging-stack.sh does not keep the default %s for existing state", entry.variable)
		}
	}
}

func TestEveryAutoscaledServiceHasADisruptionBudgetThatStillAllowsADrain(t *testing.T) {
	kust, err := os.ReadFile("kustomization.yaml")
	if err != nil {
		t.Fatalf("read kustomization.yaml: %v", err)
	}
	if !strings.Contains(string(kust), "- pdb.yaml") {
		t.Fatalf("kustomization.yaml missing resource pdb.yaml")
	}
	budgets := splitYAMLDocs(t, "pdb.yaml")
	targetRe := regexp.MustCompile(`scaleTargetRef:(?:\n\s+\w+:[^\n]+)*?\n\s+name:\s*(\S+)`)
	for _, autoscaler := range splitYAMLDocs(t, "hpa.yaml") {
		target := targetRe.FindStringSubmatch(autoscaler.raw)[1]
		covered := false
		for _, budget := range budgets {
			if budget.kind == "PodDisruptionBudget" && strings.Contains(budget.raw, "app: "+target) {
				covered = strings.Contains(budget.raw, "maxUnavailable: 1") && !strings.Contains(budget.raw, "minAvailable")
			}
		}
		if !covered {
			t.Errorf("%s has no PodDisruptionBudget with maxUnavailable: 1", target)
		}
	}
}

func TestNodePortServicesAcceptTrafficFromOtherNodes(t *testing.T) {
	open := map[string]string{"api-gateway": "8080", "backoffice-support-service": "8088"}
	for app, port := range open {
		allowed := false
		for _, doc := range splitYAMLDocs(t, "network-policies.yaml") {
			selector, rules, found := strings.Cut(doc.raw, "\n  ingress:")
			if found && selectorMatches(selector+"\n", app, nil) && strings.Contains(selector, "app: "+app) {
				allowed = allowed || !strings.Contains(rules, "from:") && listedPorts(rules)[port]
			}
		}
		if !allowed {
			t.Errorf("%s:%s is only reachable from inside the namespace", app, port)
		}
	}
}
