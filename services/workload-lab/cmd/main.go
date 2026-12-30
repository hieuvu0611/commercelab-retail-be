// Command workload-lab provides an isolated dev/staging-only API and Redpanda worker for heavy CPU/RAM and queue tests.
package main

import (
	"log"
	"os"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/httpserver"
	"github.com/hieuvu0611/commercelab-retail-be/services/workload-lab/internal/lab"
)

func main() {
	cfg, err := lab.LoadConfig(os.Getenv)
	if err != nil {
		log.Fatalf("[workload-lab] %v", err)
	}
	store := lab.NewStore(lab.DefaultStoreLimit)

	var queue lab.Queue
	switch {
	case cfg.Mode == lab.ModeWorker && len(cfg.Brokers) > 0:
		queue, err = lab.NewKafkaWorker(cfg, store, lab.DefaultExecute)
	case cfg.Mode == lab.ModeAPI && len(cfg.Brokers) > 0:
		queue, err = lab.NewKafkaProducer(cfg, store)
	default:
		queue = lab.NewLocalQueue(cfg.QueueCapacity, cfg.Workers, store, lab.DefaultExecute)
	}
	if err != nil {
		log.Fatalf("[workload-lab] queue setup failed: %v", err)
	}
	defer queue.Close()

	log.Printf("[workload-lab] starting mode=%s port=%s queueCapacity=%d workers=%d brokers=%v",
		cfg.Mode, cfg.Port, cfg.QueueCapacity, cfg.Workers, cfg.Brokers)
	if err := httpserver.ListenAndServe(":"+cfg.Port, lab.NewHandler(cfg.InternalToken, store, queue)); err != nil {
		log.Fatalf("[workload-lab] server stopped: %v", err)
	}
}
