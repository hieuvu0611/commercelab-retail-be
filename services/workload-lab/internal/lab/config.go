package lab

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	ModeAPI    = "api"
	ModeWorker = "worker"

	DefaultPort          = "8090"
	DefaultQueueCapacity = 32
	DefaultWorkers       = 2
	DefaultStoreLimit    = 256
	DefaultTopic         = "lab.heavy.jobs"
	DefaultConsumerGroup = "workload-lab-worker"

	MaxImageDim       = 2048
	MaxImageCount     = 10
	MaxAggregateItems = 5_000_000
)

var allowedEnvironments = map[string]bool{"dev": true, "staging": true}

type Config struct {
	Mode          string
	Port          string
	InternalToken string
	QueueCapacity int
	Workers       int
	Brokers       []string
	Topic         string
	ConsumerGroup string
}

// CheckAllowed mirrors pkg/faultinject: refuse to start outside dev or staging.
func CheckAllowed(getenv func(string) string) error {
	env := strings.ToLower(strings.TrimSpace(getenv("APP_ENV")))
	if !allowedEnvironments[env] {
		return errors.New("workload-lab: requires APP_ENV=dev or APP_ENV=staging")
	}
	if strings.TrimSpace(getenv("INTERNAL_SERVICE_TOKEN")) == "" {
		return errors.New("workload-lab: INTERNAL_SERVICE_TOKEN is required")
	}
	return nil
}

func LoadConfig(getenv func(string) string) (Config, error) {
	if err := CheckAllowed(getenv); err != nil {
		return Config{}, err
	}
	mode := strings.ToLower(strings.TrimSpace(getenv("LAB_MODE")))
	if mode == "" {
		mode = ModeAPI
	}
	if mode != ModeAPI && mode != ModeWorker {
		return Config{}, fmt.Errorf("workload-lab: LAB_MODE must be %q or %q, got %q", ModeAPI, ModeWorker, mode)
	}
	port := strings.TrimSpace(getenv("WORKLOAD_LAB_PORT"))
	if port == "" {
		port = DefaultPort
	}
	topic := strings.TrimSpace(getenv("LAB_TOPIC"))
	if topic == "" {
		topic = DefaultTopic
	}
	group := strings.TrimSpace(getenv("LAB_CONSUMER_GROUP"))
	if group == "" {
		group = DefaultConsumerGroup
	}
	var brokers []string
	for _, part := range strings.Split(getenv("REDPANDA_BROKERS"), ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			brokers = append(brokers, trimmed)
		}
	}
	return Config{
		Mode:          mode,
		Port:          port,
		InternalToken: strings.TrimSpace(getenv("INTERNAL_SERVICE_TOKEN")),
		QueueCapacity: positiveInt(getenv("LAB_QUEUE_CAPACITY"), DefaultQueueCapacity),
		Workers:       positiveInt(getenv("LAB_WORKERS"), DefaultWorkers),
		Brokers:       brokers,
		Topic:         topic,
		ConsumerGroup: group,
	}, nil
}

func positiveInt(raw string, fallback int) int {
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}
