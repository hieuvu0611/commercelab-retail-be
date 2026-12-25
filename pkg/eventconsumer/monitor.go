package eventconsumer

import (
	"context"
	"log"
	"strconv"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/telemetry"
)

const monitorInterval = 15 * time.Second

const (
	metricLag     = "commercelab_event_consumer_lag"
	metricParked  = "commercelab_event_parked_total"
	metricPending = "commercelab_event_dead_letter_pending"
)

type backlogKey struct {
	group, topic string
	partition    int32
}

var (
	statsMu       sync.Mutex
	lags          = map[backlogKey]int64{}
	deadLetters   = map[string]int64{}
	parkedByGroup = map[string]int64{}
	registerStats sync.Once
)

func countParked(group string) {
	statsMu.Lock()
	defer statsMu.Unlock()
	parkedByGroup[group]++
}

func collectStats(context.Context) []telemetry.GaugeSample {
	statsMu.Lock()
	defer statsMu.Unlock()
	var samples []telemetry.GaugeSample
	for key, lag := range lags {
		samples = append(samples, telemetry.GaugeSample{Name: metricLag, Help: "Messages of a topic partition the consumer group has not committed yet.",
			Labels: map[string]string{"group": key.group, "topic": key.topic, "partition": strconv.Itoa(int(key.partition))}, Value: float64(lag)})
	}
	for group, count := range parkedByGroup {
		samples = append(samples, telemetry.GaugeSample{Name: metricParked, Help: "Messages this process parked in a dead-letter topic.",
			Labels: map[string]string{"group": group}, Value: float64(count)})
	}
	for group, count := range deadLetters {
		samples = append(samples, telemetry.GaugeSample{Name: metricPending, Help: "Parked messages that have not been replayed.",
			Labels: map[string]string{"group": group}, Value: float64(count)})
	}
	return samples
}

func monitor(ctx context.Context, client *kgo.Client, cfg Config) {
	registerStats.Do(func() { telemetry.DefaultRegistry().RegisterCollector(collectStats) })
	statsMu.Lock()
	parkedByGroup[cfg.Group] += 0
	statsMu.Unlock()
	admin := kadm.NewClient(client)
	ticker := time.NewTicker(monitorInterval)
	defer ticker.Stop()
	for {
		if err := refreshBacklog(ctx, admin, cfg); err != nil && ctx.Err() == nil {
			log.Printf("[eventconsumer] read backlog of %s: %v", cfg.Group, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func refreshBacklog(ctx context.Context, admin *kadm.Client, cfg Config) error {
	ctx, cancel := context.WithTimeout(ctx, publishTimeout)
	defer cancel()
	for _, topic := range []string{cfg.Topic, RetryTopic(cfg.Group)} {
		pending, err := uncommitted(ctx, admin, cfg.Group, topic)
		if err != nil {
			return err
		}
		statsMu.Lock()
		for partition, count := range pending {
			lags[backlogKey{cfg.Group, topic, partition}] = count
		}
		statsMu.Unlock()
	}
	starts, ends, err := topicBounds(ctx, admin, DeadLetterTopic(cfg.Group))
	if err != nil {
		return err
	}
	var total int64
	for partition, end := range ends {
		total += end - starts[partition]
	}
	statsMu.Lock()
	deadLetters[cfg.Group] = total
	statsMu.Unlock()
	return nil
}

func uncommitted(ctx context.Context, admin *kadm.Client, group, topic string) (map[int32]int64, error) {
	starts, ends, err := topicBounds(ctx, admin, topic)
	if err != nil {
		return nil, err
	}
	committed, err := admin.FetchOffsets(ctx, group)
	if err != nil {
		return nil, err
	}
	pending := map[int32]int64{}
	for partition, end := range ends {
		from := starts[partition]
		if offset, ok := committed.Lookup(topic, partition); ok && offset.Err == nil && offset.At > from {
			from = offset.At
		}
		pending[partition] = max(end-from, 0)
	}
	return pending, nil
}

func topicBounds(ctx context.Context, admin *kadm.Client, topic string) (map[int32]int64, map[int32]int64, error) {
	read := func(list func(context.Context, ...string) (kadm.ListedOffsets, error)) (map[int32]int64, error) {
		listed, err := list(ctx, topic)
		if err != nil {
			return nil, err
		}
		if err := listed.Error(); err != nil {
			return nil, err
		}
		offsets := map[int32]int64{}
		listed.Each(func(o kadm.ListedOffset) { offsets[o.Partition] = o.Offset })
		return offsets, nil
	}
	starts, err := read(admin.ListStartOffsets)
	if err != nil {
		return nil, nil, err
	}
	ends, err := read(admin.ListEndOffsets)
	if err != nil {
		return nil, nil, err
	}
	return starts, ends, nil
}
