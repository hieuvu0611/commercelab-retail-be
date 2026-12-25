package configtest

import (
	"os"
	"strings"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/config"
)

func IsolateFromHostEnvironment(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if len(config.ProductionProblems(map[string]string{name: value})) > 0 {
			t.Setenv(name, "")
		}
	}
}
