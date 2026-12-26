package httpserver

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/faultinject"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/instance"
)

const (
	drainDelayEnv     = "SHUTDOWN_DRAIN_SECONDS"
	readHeaderTimeout = 10 * time.Second
	maxDrainSeconds   = 20
	shutdownTimeout   = 20 * time.Second
)

func ListenAndServe(addr string, handler http.Handler) error {
	handler, injector, err := faultinject.Wrap(handler, os.Getenv)
	if err != nil {
		return err
	}
	if injector != nil {
		log.Printf("fault injection is enabled on %s", addr)
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	handler = instance.Wrap(handler, instance.Address(listener.Addr().String()), os.Getenv)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	return Serve(ctx, listener, handler, drainDelay(os.Getenv(drainDelayEnv)))
}

func Serve(ctx context.Context, listener net.Listener, handler http.Handler, drain time.Duration) error {
	probe := newReadiness()
	server := &http.Server{Handler: probe.wrap(handler), ReadHeaderTimeout: readHeaderTimeout}
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(listener) }()

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	probe.draining.Store(true)
	log.Printf("shutting down: draining for %s", drain)
	time.Sleep(drain)

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return server.Close()
		}
		return err
	}
	return nil
}

func drainDelay(raw string) time.Duration {
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds < 0 {
		return 0
	}
	return time.Duration(min(seconds, maxDrainSeconds)) * time.Second
}
