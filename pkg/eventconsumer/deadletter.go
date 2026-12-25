package eventconsumer

import (
	"context"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

const (
	headerPrefix   = "dlq-"
	headerGroup    = "dlq-group"
	headerError    = "dlq-error"
	headerAttempts = "dlq-attempts"
	headerTopic    = "dlq-topic"
	headerOffset   = "dlq-offset"
	headerParkedAt = "dlq-parked-at"

	publishTimeout = 10 * time.Second
	maxErrorBytes  = 1000
)

func DeadLetterTopic(group string) string { return group + ".dlq" }

func RetryTopic(group string) string { return group + ".retry" }

func ensureTopics(ctx context.Context, client *kgo.Client, cfg Config) error {
	forever := "-1"
	keepForever := map[string]*string{"retention.ms": &forever, "retention.bytes": &forever}
	if err := ensureTopic(ctx, client, cfg.Topic, nil); err != nil {
		return err
	}
	if err := ensureTopic(ctx, client, RetryTopic(cfg.Group), keepForever); err != nil {
		return err
	}
	return ensureTopic(ctx, client, DeadLetterTopic(cfg.Group), keepForever)
}

func originalHeaders(headers []kgo.RecordHeader) []kgo.RecordHeader {
	return slices.DeleteFunc(slices.Clone(headers), func(h kgo.RecordHeader) bool { return strings.HasPrefix(h.Key, headerPrefix) })
}

func deadLetter(group string, rec *kgo.Record, cause error, attempts int, at time.Time) *kgo.Record {
	reason := cause.Error()
	if len(reason) > maxErrorBytes {
		reason = strings.ToValidUTF8(reason[:maxErrorBytes], "")
	}
	headers := originalHeaders(rec.Headers)
	for _, h := range [][2]string{
		{headerGroup, group},
		{headerError, reason},
		{headerAttempts, strconv.Itoa(attempts)},
		{headerTopic, rec.Topic},
		{headerOffset, strconv.FormatInt(rec.Offset, 10)},
		{headerParkedAt, at.UTC().Format(time.RFC3339)},
	} {
		headers = append(headers, kgo.RecordHeader{Key: h[0], Value: []byte(h[1])})
	}
	return &kgo.Record{Topic: DeadLetterTopic(group), Key: rec.Key, Value: rec.Value, Headers: headers}
}

func park(ctx context.Context, client *kgo.Client, cfg Config, policy retryPolicy, rec *kgo.Record, cause error, attempts int) bool {
	parked := deadLetter(cfg.Group, rec, cause, attempts, time.Now())
	for ctx.Err() == nil {
		err := client.ProduceSync(ctx, parked).FirstErr()
		if err == nil {
			countParked(cfg.Group)
			log.Printf("[eventconsumer] PARKED %s offset %d in %s after %d attempt(s): %v", rec.Topic, rec.Offset, parked.Topic, attempts, cause)
			return true
		}
		log.Printf("[eventconsumer] cannot park %s offset %d, will retry: %v", rec.Topic, rec.Offset, err)
		if err := ensureTopics(ctx, client, cfg); err != nil {
			log.Printf("[eventconsumer] recreate topics of %s: %v", cfg.Group, err)
		}
		if !pause(ctx, policy.delay) {
			return false
		}
		parked = deadLetter(cfg.Group, rec, cause, attempts, time.Now())
	}
	return false
}
