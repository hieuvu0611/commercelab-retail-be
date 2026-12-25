package eventconsumer

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

type Parked struct {
	Partition int32
	Offset    int64
	Key       string
	Value     string
	Headers   map[string]string
}

func ListParked(ctx context.Context, brokers, group string) ([]Parked, error) {
	var parked []Parked
	err := drainDeadLetters(ctx, brokers, group, 0, func(_ *kgo.Client, rec *kgo.Record) error {
		headers := map[string]string{}
		for _, h := range rec.Headers {
			headers[h.Key] = string(h.Value)
		}
		parked = append(parked, Parked{Partition: rec.Partition, Offset: rec.Offset, Key: string(rec.Key), Value: string(rec.Value), Headers: headers})
		return nil
	})
	return parked, err
}

func Replay(ctx context.Context, brokers, group string, limit int) (int, error) {
	moved := 0
	err := drainDeadLetters(ctx, brokers, group, limit, func(client *kgo.Client, rec *kgo.Record) error {
		retry := &kgo.Record{Topic: RetryTopic(group), Key: rec.Key, Value: rec.Value, Headers: originalHeaders(rec.Headers)}
		if err := client.ProduceSync(ctx, retry).FirstErr(); err != nil {
			return fmt.Errorf("publish to %s: %w", retry.Topic, err)
		}
		offsets := kadm.Offsets{}
		offsets.Add(kadm.Offset{Topic: rec.Topic, Partition: rec.Partition, At: rec.Offset + 1, LeaderEpoch: -1})
		deleted, err := kadm.NewClient(client).DeleteRecords(ctx, offsets)
		if err == nil {
			err = deleted.Error()
		}
		if err != nil {
			return fmt.Errorf("remove the replayed message from %s: %w", rec.Topic, err)
		}
		moved++
		return nil
	})
	return moved, err
}

func drainDeadLetters(ctx context.Context, brokers, group string, limit int, visit func(*kgo.Client, *kgo.Record) error) error {
	if group == "" {
		return errors.New("a consumer group is required")
	}
	seeds := kgo.SeedBrokers(strings.Split(brokers, ",")...)
	admin, err := kgo.NewClient(seeds)
	if err != nil {
		return err
	}
	defer admin.Close()
	topic := DeadLetterTopic(group)
	adm := kadm.NewClient(admin)
	starts, ends, err := topicBounds(ctx, adm, topic)
	if err != nil {
		return fmt.Errorf("read %s: %w", topic, err)
	}
	from := map[int32]kgo.Offset{}
	remaining := int64(0)
	for partition, end := range ends {
		at := starts[partition]
		if end > at {
			from[partition] = kgo.NewOffset().At(at)
			remaining += end - at
		}
	}
	if remaining == 0 {
		return nil
	}
	reader, err := kgo.NewClient(seeds, kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{topic: from}))
	if err != nil {
		return err
	}
	defer reader.Close()
	visited := 0
	for remaining > 0 && (limit <= 0 || visited < limit) {
		fetches := reader.PollFetches(ctx)
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fetches.Err(); err != nil {
			return err
		}
		for _, rec := range fetches.Records() {
			if rec.Offset >= ends[rec.Partition] || (limit > 0 && visited >= limit) {
				continue
			}
			if err := visit(admin, rec); err != nil {
				return err
			}
			visited++
			remaining--
		}
	}
	return nil
}
