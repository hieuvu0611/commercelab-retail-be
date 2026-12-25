//go:build integration

package eventconsumer

import (
	"context"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/outbox"
)

func TestConsumerRetriesAFailedEventAndDeliversInOrder(t *testing.T) {
	brokers := os.Getenv("REDPANDA_BROKERS")
	if brokers == "" {
		t.Skip("REDPANDA_BROKERS is not set; run `make test-integration`")
	}
	run := time.Now().UnixNano()
	topic := fmt.Sprintf("commercelab.it%d.events", run)
	pub, err := outbox.NewKafkaPublisher(brokers)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for _, id := range []string{"e1", "e2"} {
		value := fmt.Sprintf(`{"eventId":"%s","eventType":"t","aggregateType":"X","aggregateId":"A"}`, id)
		if err := pub.Publish(ctx, topic, "A", []byte(value), nil); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	var seen []string
	failedOnce := false
	done := make(chan struct{})
	h := func(_ context.Context, e events.DomainEvent) error {
		mu.Lock()
		defer mu.Unlock()
		if e.EventID == "e1" && !failedOnce {
			failedOnce = true
			return fmt.Errorf("transient")
		}
		seen = append(seen, e.EventID)
		if len(seen) == 2 {
			close(done)
		}
		return nil
	}
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		_ = Run(runCtx, Config{Brokers: brokers, Group: fmt.Sprintf("g%d", run), Topic: topic, RetryDelay: 50 * time.Millisecond}, h)
	}()
	select {
	case <-done:
	case <-time.After(45 * time.Second):
		t.Fatalf("timed out, seen %v", seen)
	}
	mu.Lock()
	defer mu.Unlock()
	if seen[0] != "e1" || seen[1] != "e2" || !failedOnce {
		t.Fatalf("seen = %v, failedOnce = %v", seen, failedOnce)
	}
}

func TestConsumerParksPoisonMessagesAndReplaysThem(t *testing.T) {
	brokers := os.Getenv("REDPANDA_BROKERS")
	if brokers == "" {
		t.Skip("REDPANDA_BROKERS is not set; run `make test-integration`")
	}
	t.Setenv(maxAttemptsEnv, "2")
	run := time.Now().UnixNano()
	topic, group := fmt.Sprintf("commercelab.dlq%d.events", run), fmt.Sprintf("dlq%d", run)
	pub, err := outbox.NewKafkaPublisher(brokers)
	if err != nil {
		t.Fatal(err)
	}
	defer pub.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	for _, value := range []string{`{"eventId":"poison","eventType":"t"}`, `not json`, `{"eventId":"good","eventType":"t"}`} {
		if err := pub.Publish(ctx, topic, "A", []byte(value), nil); err != nil {
			t.Fatal(err)
		}
	}

	var fixed atomic.Bool
	handled := make(chan string, 16)
	h := func(_ context.Context, e events.DomainEvent) error {
		if e.EventID == "poison" && !fixed.Load() {
			return fmt.Errorf("cannot process")
		}
		handled <- e.EventID
		return nil
	}
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		_ = Run(runCtx, Config{Brokers: brokers, Group: group, Topic: topic, RetryDelay: 20 * time.Millisecond}, h)
	}()
	expect := func(id string) {
		t.Helper()
		select {
		case got := <-handled:
			if got != id {
				t.Fatalf("handled %s, want %s", got, id)
			}
		case <-time.After(45 * time.Second):
			t.Fatalf("timed out waiting for %s", id)
		}
	}
	expect("good")

	parked, err := ListParked(ctx, brokers, group)
	if err != nil || len(parked) != 2 || parked[0].Value != `{"eventId":"poison","eventType":"t"}` || parked[0].Headers[headerAttempts] != "2" || parked[1].Value != `not json` {
		t.Fatalf("parked = %+v, %v", parked, err)
	}

	fixed.Store(true)
	if moved, err := Replay(ctx, brokers, group, 1); err != nil || moved != 1 {
		t.Fatalf("replay = %d, %v", moved, err)
	}
	expect("poison")
	if left, err := ListParked(ctx, brokers, group); err != nil || len(left) != 1 || left[0].Value != `not json` {
		t.Fatalf("left = %+v, %v", left, err)
	}
}
