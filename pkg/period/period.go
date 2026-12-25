package period

import (
	"strings"
	"time"
)

var BusinessZone = time.FixedZone("Asia/Ho_Chi_Minh", 7*60*60)

func Since(name string, now time.Time) *time.Time {
	daysBack := 0
	switch strings.ToUpper(strings.TrimSpace(name)) {
	case "ALL":
		return nil
	case "7D":
		daysBack = 6
	case "30D":
		daysBack = 29
	}
	local := now.In(BusinessZone)
	start := time.Date(local.Year(), local.Month(), local.Day()-daysBack, 0, 0, 0, 0, BusinessZone).UTC()
	return &start
}
