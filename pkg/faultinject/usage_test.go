package faultinject

import (
	"encoding/json"
	"net/http"
	"testing"
	"testing/fstest"
)

func TestContainerLimitsAreReadFromTheCgroup(t *testing.T) {
	limits := readLimits(fstest.MapFS{
		"memory.max": {Data: []byte("262144000\n")},
		"cpu.max":    {Data: []byte("5000 100000\n")},
	})
	if limits.memoryBytes != 262144000 || limits.cpuCores != 0.05 {
		t.Fatalf("limits %+v", limits)
	}
}

func TestMissingOrUnlimitedCgroupReportsNoLimit(t *testing.T) {
	for name, files := range map[string]fstest.MapFS{
		"missing":   {},
		"unlimited": {"memory.max": {Data: []byte("max\n")}, "cpu.max": {Data: []byte("max 100000\n")}},
	} {
		if limits := readLimits(files); limits.memoryBytes != 0 || limits.cpuCores != 0 {
			t.Errorf("%s: limits %+v", name, limits)
		}
	}
}

func TestStateReportsResourceUse(t *testing.T) {
	handler, _ := enabled(t)
	reply := call(handler, http.MethodGet, Path, token, "")
	var state map[string]any
	if err := json.Unmarshal(reply.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"startedAt", "heldBytes", "cpuSeconds", "residentBytes", "memoryLimitBytes", "cpuLimitCores"} {
		if _, ok := state[field]; !ok {
			t.Errorf("missing %s in %v", field, state)
		}
	}
	if state["residentBytes"].(float64) <= 0 {
		t.Errorf("resident bytes %v", state["residentBytes"])
	}
}
