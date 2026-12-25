package eventconsumer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/contracts/events"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
)

type Handler func(ctx context.Context, e events.DomainEvent) error

// Config names what to read.
type Config struct {
	Brokers    string // comma-separated
	Group      string
	Topic      string
	RetryDelay time.Duration
}

const defaultRetryDelay = time.Second

func decode(value []byte) (events.DomainEvent, error) {
	var e events.DomainEvent
	if err := json.Unmarshal(value, &e); err != nil {
		return e, err
	}
	if e.EventID == "" || e.EventType == "" {
		return e, errors.New("event has no id or type")
	}
	return e, nil
}

func ensureTopic(ctx context.Context, client *kgo.Client, topic string, configs map[string]*string) error {
	resp, err := kadm.NewClient(client).CreateTopics(ctx, 1, 1, configs, topic)
	if err != nil {
		return err
	}
	for _, r := range resp {
		if r.Err != nil && !errors.Is(r.Err, kerr.TopicAlreadyExists) {
			return r.Err
		}
	}
	return nil
}

func Run(ctx context.Context, cfg Config, h Handler) error {
	policy, err := policyFromEnv(cfg)
	if err != nil {
		return fmt.Errorf("event consumer: %w", err)
	}
	client, err := kgo.NewClient(
		kgo.SeedBrokers(strings.Split(cfg.Brokers, ",")...),
		kgo.ConsumerGroup(cfg.Group), kgo.ConsumeTopics(cfg.Topic, RetryTopic(cfg.Group)),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()), kgo.DisableAutoCommit(),
		kgo.RecordDeliveryTimeout(publishTimeout),
	)
	if err != nil {
		return fmt.Errorf("event consumer: %w", err)
	}
	defer client.Close()
	for ctx.Err() == nil {
		if err := ensureTopics(ctx, client, cfg); err == nil {
			break
		}
		if !pause(ctx, policy.delay) {
			return nil
		}
	}
	go monitor(ctx, client, cfg)
	for ctx.Err() == nil {
		fetches := client.PollFetches(ctx)
		if fetches.IsClientClosed() {
			return nil
		}
		var needsEnsureTopic bool
		fetches.EachError(func(topic string, partition int32, err error) {
			if !errors.Is(err, context.Canceled) {
				log.Printf("[eventconsumer] fetch %s/%d: %v", topic, partition, err)
			}
			if errors.Is(err, kerr.UnknownTopicOrPartition) {
				needsEnsureTopic = true
			}
		})
		if needsEnsureTopic && ctx.Err() == nil {
			tctx, tcancel := context.WithTimeout(ctx, 5*time.Second)
			if err := ensureTopics(tctx, client, cfg); err != nil && ctx.Err() == nil {
				log.Printf("[eventconsumer] recreate topics of %s: %v", cfg.Group, err)
			}
			tcancel()
		}
		fetches.EachRecord(func(rec *kgo.Record) {
			if ctx.Err() != nil || !consume(ctx, client, cfg, policy, h, rec) {
				return
			}
			if err := client.CommitRecords(ctx, rec); err != nil && ctx.Err() == nil {
				log.Printf("[eventconsumer] commit %s offset %d: %v", rec.Topic, rec.Offset, err)
			}
		})
	}
	return nil
}

func consume(ctx context.Context, client *kgo.Client, cfg Config, policy retryPolicy, h Handler, rec *kgo.Record) bool {
	e, err := decode(rec.Value)
	if err != nil {
		return park(ctx, client, cfg, policy, rec, fmt.Errorf("undecodable message: %w", err), 0)
	}
	result := process(ctx, h, e, policy)
	switch result.outcome {
	case outcomeHandled:
		return true
	case outcomeParked:
		return park(ctx, client, cfg, policy, rec, result.err, result.attempts)
	default:
		return false
	}
}
