package period

import (
	"testing"
	"time"
)

func TestSinceStartsAtMidnightInVietnam(t *testing.T) {
	cases := []struct {
		name, period, now, want string
	}{
		{"just before local midnight", "TODAY", "2026-12-24T16:59:59Z", "2026-12-23T17:00:00Z"},
		{"at local midnight", "TODAY", "2026-12-24T17:00:00Z", "2026-12-24T17:00:00Z"},
		{"unknown means today", "", "2026-12-25T03:00:00Z", "2026-12-24T17:00:00Z"},
		{"seven calendar days including today", "7d", "2026-12-25T03:00:00Z", "2026-12-18T17:00:00Z"},
		{"thirty calendar days including today", "30D", "2026-12-25T03:00:00Z", "2026-11-25T17:00:00Z"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, c.now)
			if err != nil {
				t.Fatal(err)
			}
			got := Since(c.period, now)
			if got == nil || got.UTC().Format(time.RFC3339) != c.want {
				t.Fatalf("Since(%q, %s) = %v, want %s", c.period, c.now, got, c.want)
			}
		})
	}
}

func TestSinceAllHasNoLowerBound(t *testing.T) {
	if got := Since(" all ", time.Now()); got != nil {
		t.Fatalf("Since(ALL) = %v", got)
	}
}
