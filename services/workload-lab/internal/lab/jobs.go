package lab

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

const (
	JobKindImage     = "image"
	JobKindAggregate = "aggregate"

	StatusQueued  = "QUEUED"
	StatusRunning = "RUNNING"
	StatusDone    = "DONE"
	StatusFailed  = "FAILED"
)

var ErrQueueFull = errors.New("workload queue is full")

type JobRequest struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	Width        int    `json:"width,omitempty"`
	Height       int    `json:"height,omitempty"`
	TargetWidth  int    `json:"targetWidth,omitempty"`
	TargetHeight int    `json:"targetHeight,omitempty"`
	Count        int    `json:"count,omitempty"`
	Items        int    `json:"items,omitempty"`
	Mode         string `json:"mode,omitempty"`
}

type JobRecord struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Status     string `json:"status"`
	DurationMs int64  `json:"durationMs,omitempty"`
	Error      string `json:"error,omitempty"`
	UpdatedAt  string `json:"updatedAt"`
}

type Stats struct {
	QueueMode      string `json:"queueMode"`
	QueueCapacity  int    `json:"queueCapacity"`
	Queued         int64  `json:"queued"`
	Active         int64  `json:"active"`
	Completed      int64  `json:"completed"`
	Failed         int64  `json:"failed"`
	Rejected       int64  `json:"rejected"`
	LastDurationMs int64  `json:"lastDurationMs"`
}

type Queue interface {
	Enqueue(ctx context.Context, job JobRequest) error
	Stats() Stats
	Close()
}

type ExecuteFunc func(ctx context.Context, job JobRequest) error

func NewJobID() string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return "job-" + hex.EncodeToString(raw[:])
}

func DefaultExecute(ctx context.Context, job JobRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	switch job.Kind {
	case JobKindImage:
		count := job.Count
		if count <= 0 {
			count = 1
		}
		for range count {
			if err := ctx.Err(); err != nil {
				return err
			}
			if _, err := ResizeSyntheticPNG(job.Width, job.Height, job.TargetWidth, job.TargetHeight); err != nil {
				return err
			}
		}
		return nil
	case JobKindAggregate:
		_, _, err := Aggregate(job.Items, job.Mode)
		return err
	default:
		return fmt.Errorf("unknown job kind: %s", job.Kind)
	}
}

type Store struct {
	mu      sync.RWMutex
	limit   int
	order   []string
	records map[string]JobRecord
}

func NewStore(limit int) *Store {
	if limit <= 0 {
		limit = DefaultStoreLimit
	}
	return &Store{limit: limit, records: make(map[string]JobRecord, limit)}
}

func (s *Store) Put(record JobRecord) {
	record.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.records[record.ID]; !exists {
		if len(s.order) >= s.limit {
			oldest := s.order[0]
			s.order = s.order[1:]
			delete(s.records, oldest)
		}
		s.order = append(s.order, record.ID)
	}
	s.records[record.ID] = record
}

func (s *Store) Get(id string) (JobRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	record, ok := s.records[id]
	return record, ok
}

type LocalQueue struct {
	capacity int
	ch       chan JobRequest
	store    *Store
	execute  ExecuteFunc
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup

	active         atomic.Int64
	completed      atomic.Int64
	failed         atomic.Int64
	rejected       atomic.Int64
	lastDurationMs atomic.Int64
}

func NewLocalQueue(capacity, workers int, store *Store, execute ExecuteFunc) *LocalQueue {
	if capacity <= 0 {
		capacity = DefaultQueueCapacity
	}
	if workers <= 0 {
		workers = DefaultWorkers
	}
	ctx, cancel := context.WithCancel(context.Background())
	q := &LocalQueue{
		capacity: capacity,
		ch:       make(chan JobRequest, capacity),
		store:    store,
		execute:  execute,
		ctx:      ctx,
		cancel:   cancel,
	}
	for range workers {
		q.wg.Add(1)
		go q.worker()
	}
	return q
}

func (q *LocalQueue) Enqueue(_ context.Context, job JobRequest) error {
	select {
	case q.ch <- job:
		q.store.Put(JobRecord{ID: job.ID, Kind: job.Kind, Status: StatusQueued})
		return nil
	default:
		q.rejected.Add(1)
		return ErrQueueFull
	}
}

func (q *LocalQueue) worker() {
	defer q.wg.Done()
	for job := range q.ch {
		q.active.Add(1)
		q.store.Put(JobRecord{ID: job.ID, Kind: job.Kind, Status: StatusRunning})
		started := time.Now()
		err := q.execute(q.ctx, job)
		elapsed := time.Since(started).Milliseconds()
		q.lastDurationMs.Store(elapsed)
		q.active.Add(-1)
		if err != nil {
			q.failed.Add(1)
			q.store.Put(JobRecord{ID: job.ID, Kind: job.Kind, Status: StatusFailed, DurationMs: elapsed, Error: err.Error()})
			continue
		}
		q.completed.Add(1)
		q.store.Put(JobRecord{ID: job.ID, Kind: job.Kind, Status: StatusDone, DurationMs: elapsed})
	}
}

func (q *LocalQueue) Stats() Stats {
	return Stats{
		QueueMode:      "local",
		QueueCapacity:  q.capacity,
		Queued:         int64(len(q.ch)),
		Active:         q.active.Load(),
		Completed:      q.completed.Load(),
		Failed:         q.failed.Load(),
		Rejected:       q.rejected.Load(),
		LastDurationMs: q.lastDurationMs.Load(),
	}
}

func (q *LocalQueue) Close() {
	q.cancel()
	close(q.ch)
	q.wg.Wait()
}

// KafkaQueue backs API enqueue or worker consumption with Redpanda.
// In split API/worker mode, query both workload-lab-api and workload-lab-worker /api/v1/lab/stats.
type KafkaQueue struct {
	capacity int
	topic    string
	client   *kgo.Client
	store    *Store
	inflight chan struct{}

	queued         atomic.Int64
	active         atomic.Int64
	completed      atomic.Int64
	failed         atomic.Int64
	rejected       atomic.Int64
	lastDurationMs atomic.Int64
}

func NewKafkaProducer(cfg Config, store *Store) (*KafkaQueue, error) {
	client, err := kgo.NewClient(
		kgo.SeedBrokers(cfg.Brokers...),
		kgo.AllowAutoTopicCreation(),
	)
	if err != nil {
		return nil, err
	}
	return &KafkaQueue{
		capacity: cfg.QueueCapacity,
		topic:    cfg.Topic,
		client:   client,
		store:    store,
		inflight: make(chan struct{}, cfg.QueueCapacity),
	}, nil
}

func (q *KafkaQueue) Enqueue(ctx context.Context, job JobRequest) error {
	select {
	case q.inflight <- struct{}{}:
	default:
		q.rejected.Add(1)
		return ErrQueueFull
	}
	defer func() { <-q.inflight }()

	payload, err := json.Marshal(job)
	if err != nil {
		q.failed.Add(1)
		return err
	}
	produceCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := q.client.ProduceSync(produceCtx, &kgo.Record{Topic: q.topic, Key: []byte(job.ID), Value: payload}).FirstErr(); err != nil {
		q.rejected.Add(1)
		return ErrQueueFull
	}
	q.queued.Add(1)
	q.store.Put(JobRecord{ID: job.ID, Kind: job.Kind, Status: StatusQueued})
	return nil
}

func (q *KafkaQueue) Stats() Stats {
	return Stats{
		QueueMode:      "redpanda-producer",
		QueueCapacity:  q.capacity,
		Queued:         q.queued.Load(),
		Active:         int64(len(q.inflight)),
		Completed:      q.completed.Load(),
		Failed:         q.failed.Load(),
		Rejected:       q.rejected.Load(),
		LastDurationMs: q.lastDurationMs.Load(),
	}
}

func (q *KafkaQueue) Close() {
	q.client.Close()
}

type KafkaWorker struct {
	capacity int
	client   *kgo.Client
	store    *Store
	execute  ExecuteFunc
	sem      chan struct{}
	cancel   context.CancelFunc
	wg       sync.WaitGroup

	active         atomic.Int64
	completed      atomic.Int64
	failed         atomic.Int64
	lastDurationMs atomic.Int64
}

func NewKafkaWorker(cfg Config, store *Store, execute ExecuteFunc) (*KafkaWorker, error) {
	client, err := kgo.NewClient(
		kgo.SeedBrokers(cfg.Brokers...),
		kgo.ConsumerGroup(cfg.ConsumerGroup),
		kgo.ConsumeTopics(cfg.Topic),
		kgo.AllowAutoTopicCreation(),
	)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	w := &KafkaWorker{
		capacity: cfg.QueueCapacity,
		client:   client,
		store:    store,
		execute:  execute,
		sem:      make(chan struct{}, max(1, cfg.Workers)),
		cancel:   cancel,
	}
	w.wg.Add(1)
	go w.loop(ctx)
	return w, nil
}

func (w *KafkaWorker) loop(ctx context.Context) {
	defer w.wg.Done()
	for {
		fetches := w.client.PollFetches(ctx)
		if ctx.Err() != nil {
			return
		}
		if errs := fetches.Errors(); len(errs) > 0 {
			time.Sleep(250 * time.Millisecond)
			continue
		}
		fetches.EachRecord(func(rec *kgo.Record) {
			var job JobRequest
			if err := json.Unmarshal(rec.Value, &job); err != nil {
				w.failed.Add(1)
				return
			}
			w.sem <- struct{}{}
			w.wg.Add(1)
			go func(item JobRequest) {
				defer w.wg.Done()
				defer func() { <-w.sem }()
				w.active.Add(1)
				w.store.Put(JobRecord{ID: item.ID, Kind: item.Kind, Status: StatusRunning})
				started := time.Now()
				err := w.execute(ctx, item)
				elapsed := time.Since(started).Milliseconds()
				w.lastDurationMs.Store(elapsed)
				w.active.Add(-1)
				if err != nil {
					w.failed.Add(1)
					w.store.Put(JobRecord{ID: item.ID, Kind: item.Kind, Status: StatusFailed, DurationMs: elapsed, Error: err.Error()})
					return
				}
				w.completed.Add(1)
				w.store.Put(JobRecord{ID: item.ID, Kind: item.Kind, Status: StatusDone, DurationMs: elapsed})
			}(job)
		})
	}
}

func (w *KafkaWorker) Enqueue(_ context.Context, _ JobRequest) error {
	return errors.New("worker mode does not accept job submissions")
}

func (w *KafkaWorker) Stats() Stats {
	return Stats{
		QueueMode:      "redpanda-worker",
		QueueCapacity:  w.capacity,
		Active:         w.active.Load(),
		Completed:      w.completed.Load(),
		Failed:         w.failed.Load(),
		LastDurationMs: w.lastDurationMs.Load(),
	}
}

func (w *KafkaWorker) Close() {
	w.cancel()
	w.client.Close()
	w.wg.Wait()
}
