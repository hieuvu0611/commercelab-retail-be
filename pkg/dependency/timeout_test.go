package dependency

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestAStoreThatDidNotAnswerInTimeCountsAsUnavailable(t *testing.T) {
	if !IsUnavailable(fmt.Errorf("begin: %w", context.DeadlineExceeded)) {
		t.Fatal("a timed out connection wait must answer 503")
	}
	if IsUnavailable(errors.New("duplicate key")) || IsUnavailable(context.Canceled) {
		t.Fatal("other failures must keep their own status")
	}
}
