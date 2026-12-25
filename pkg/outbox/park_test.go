package outbox

import (
	"errors"
	"fmt"
	"testing"

	"github.com/twmb/franz-go/pkg/kerr"
)

func TestOnlyRowSpecificPublishFailuresParkARow(t *testing.T) {
	for _, err := range []error{kerr.MessageTooLarge, fmt.Errorf("produce: %w", kerr.InvalidRecord), kerr.InvalidTopicException} {
		if !isRowFailure(err) {
			t.Errorf("%v should park the row", err)
		}
	}
	for _, err := range []error{errors.New("broker down"), kerr.NotLeaderForPartition, kerr.TopicAuthorizationFailed} {
		if isRowFailure(err) {
			t.Errorf("%v must keep the row pending", err)
		}
	}
}

func TestParkedRowsCanOnlyBeReplayedInKnownTables(t *testing.T) {
	if !knownTable(OrdersTable) || !knownTable("fulfillment.outbox_events") {
		t.Error("service outbox tables must be accepted")
	}
	if knownTable("orders.orders; DROP TABLE x") {
		t.Error("accepted an unknown table")
	}
}
