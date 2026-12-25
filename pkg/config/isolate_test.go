package config

import (
	"os"
	"strings"
	"testing"
)

func isolateFromHostEnvironment(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if len(ProductionProblems(map[string]string{name: value})) > 0 {
			t.Setenv(name, "")
		}
	}
}
