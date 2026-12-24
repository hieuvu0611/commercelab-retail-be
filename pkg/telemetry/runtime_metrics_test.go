package telemetry

import (
	"context"
	"strings"
	"testing"
)

func TestRenderReportsTheGoroutineCount(t *testing.T) {
	registry := NewRegistry("probe")

	if body := registry.Render(context.Background()); !strings.Contains(body, `commercelab_goroutines{service="probe"} `) {
		t.Fatalf("metrics lack the goroutine gauge:\n%s", body)
	}
}
