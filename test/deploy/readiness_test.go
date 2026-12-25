package deploy_test

import (
	"os"
	"regexp"
	"testing"
)

func TestApplicationContainersAreHealthyOnlyWhenTheirDependenciesAre(t *testing.T) {
	compose, err := os.ReadFile("../../docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	probes := regexp.MustCompile(`http://localhost:80[89]\d/(\w+)`).FindAllStringSubmatch(string(compose), -1)
	if len(probes) != 10 {
		t.Fatalf("expected a healthcheck for each of the 10 services, found %d", len(probes))
	}
	for _, probe := range probes {
		if probe[1] != "ready" {
			t.Errorf("%s ignores dependencies, so a broken release would not be rolled back", probe[0])
		}
	}
}
