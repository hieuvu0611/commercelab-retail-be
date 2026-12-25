package eventconsumer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/dependency"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/svcclient"
)

func testPolicy() retryPolicy {
	return retryPolicy{maxAttempts: 3, delay: time.Millisecond, maxDelay: 2 * time.Millisecond, unavailableLimit: time.Hour}
}

var event = events.DomainEvent{EventID: "e", EventType: "t"}

func TestProcessParksAPoisonEventAfterTheAttemptLimit(t *testing.T) {
	calls := 0
	result := process(context.Background(), func(context.Context, events.DomainEvent) error {
		calls++
		return errors.New("bad data")
	}, event, testPolicy())
	if result.outcome != outcomeParked || result.attempts != 3 || calls != 3 || result.err == nil {
		t.Fatalf("result = %+v after %d calls", result, calls)
	}
}

func TestProcessParksAPermanentFailureAtOnce(t *testing.T) {
	result := process(context.Background(), func(context.Context, events.DomainEvent) error {
		return Permanent(errors.New("payload has no order"))
	}, event, testPolicy())
	if result.outcome != outcomeParked || result.attempts != 1 {
		t.Fatalf("result = %+v", result)
	}
}

func TestProcessParksAPanickingHandler(t *testing.T) {
	result := process(context.Background(), func(context.Context, events.DomainEvent) error {
		panic("nil map")
	}, event, testPolicy())
	if result.outcome != outcomeParked || result.attempts != 3 {
		t.Fatalf("result = %+v", result)
	}
}

func TestProcessKeepsWaitingWhileADependencyIsDown(t *testing.T) {
	calls := 0
	result := process(context.Background(), func(context.Context, events.DomainEvent) error {
		calls++
		if calls < 10 {
			return dependency.Wrap(errors.New("store down"))
		}
		return nil
	}, event, testPolicy())
	if result.outcome != outcomeHandled || calls != 10 {
		t.Fatalf("result = %+v after %d calls", result, calls)
	}
}

func TestProcessEventuallyParksAnEventThatStaysUnavailable(t *testing.T) {
	policy := testPolicy()
	policy.unavailableLimit = 10 * time.Millisecond
	result := process(context.Background(), func(context.Context, events.DomainEvent) error {
		return dependency.ErrUnavailable
	}, event, policy)
	if result.outcome != outcomeParked {
		t.Fatalf("result = %+v", result)
	}
}

func TestProcessStopsWithoutParkingWhenTheContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	result := process(ctx, func(context.Context, events.DomainEvent) error {
		cancel()
		return Permanent(errors.New("interrupted"))
	}, event, testPolicy())
	if result.outcome != outcomeStopped {
		t.Fatalf("result = %+v", result)
	}
}

func TestTransientFailuresAreSeparatedFromPoisonOnes(t *testing.T) {
	transient := []error{
		dependency.Wrap(errors.New("down")),
		context.DeadlineExceeded,
		io.ErrUnexpectedEOF,
		fmt.Errorf("record: %w", &net.OpError{Op: "dial", Err: errors.New("refused")}),
		&pgconn.PgError{Code: "57P01"},
		&pgconn.PgError{Code: "40001"},
		&svcclient.APIError{Status: 503},
		&svcclient.APIError{Status: 429},
	}
	for _, err := range transient {
		if !isTransient(err) {
			t.Errorf("%v should not count towards parking", err)
		}
	}
	poison := []error{
		errors.New("bad data"),
		&pgconn.PgError{Code: "23505"},
		&svcclient.APIError{Status: 500},
		&svcclient.APIError{Status: 409},
		dependency.Wrap(&pgconn.PgError{Code: "22001"}),
	}
	for _, err := range poison {
		if isTransient(err) {
			t.Errorf("%v should count towards parking", err)
		}
	}
}

func TestDeadLetterRecordKeepsTheOriginalMessage(t *testing.T) {
	original := &kgo.Record{Topic: "commercelab.order.events", Partition: 0, Offset: 42, Key: []byte("O-1"), Value: []byte("not json"),
		Headers: []kgo.RecordHeader{{Key: "event-id", Value: []byte("evt-1")}, {Key: headerError, Value: []byte("old")}}}
	parked := deadLetter("payment-service-cod", original, errors.New("boom"), 5, time.Unix(0, 0))
	if parked.Topic != "payment-service-cod.dlq" || string(parked.Key) != "O-1" || string(parked.Value) != "not json" {
		t.Fatalf("parked = %+v", parked)
	}
	want := map[string]string{"event-id": "evt-1", headerError: "boom", headerAttempts: "5", headerTopic: "commercelab.order.events", headerOffset: "42"}
	seen := map[string]int{}
	for _, h := range parked.Headers {
		seen[h.Key]++
		if expected, ok := want[h.Key]; ok && string(h.Value) != expected {
			t.Errorf("header %s = %q, want %q", h.Key, h.Value, expected)
		}
	}
	for key := range want {
		if seen[key] != 1 {
			t.Errorf("header %s appears %d times", key, seen[key])
		}
	}
}

func TestPolicyReadsTheEnvironment(t *testing.T) {
	t.Setenv(maxAttemptsEnv, "4")
	t.Setenv(unavailableLimitEnv, "2m")
	policy, err := policyFromEnv(Config{})
	if err != nil || policy.maxAttempts != 4 || policy.unavailableLimit != 2*time.Minute {
		t.Fatalf("policy = %+v, %v", policy, err)
	}
	t.Setenv(maxAttemptsEnv, "0")
	if _, err := policyFromEnv(Config{}); err == nil {
		t.Fatal("accepted zero attempts")
	}
}
