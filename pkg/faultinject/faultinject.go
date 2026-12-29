package faultinject

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

const (
	Path = "/internal/faults"

	enabledEnv  = "FAULT_INJECTION_ENABLED"
	tokenEnv    = "INTERNAL_SERVICE_TOKEN"
	appEnv      = "APP_ENV"
	tokenHeader = "X-Internal-Token"

	kindMemory  = "memory"
	kindCPU     = "cpu"
	kindLatency = "latency"
	kindErrors  = "errors"
	kindCrash   = "crash"
	kindReset   = "reset"

	maxDurationSeconds = 60
	crashDelay         = 200 * time.Millisecond
	chunkBytes         = 1 << 20
	pageBytes          = 4096
)

var limits = map[string]int{kindMemory: 1024, kindCPU: 8, kindLatency: 10000, kindErrors: 100}

type command struct {
	Kind            string `json:"kind"`
	Magnitude       int    `json:"magnitude"`
	DurationSeconds int    `json:"durationSeconds"`
}

type fault struct {
	magnitude int
	until     time.Time
}

type Injector struct {
	next      http.Handler
	token     string
	startedAt time.Time
	now       func() time.Time
	exit      func(int)

	mu     sync.Mutex
	active map[string]fault
	cancel map[string]context.CancelFunc
	held   map[*byte][]byte
}

var allowedEnvironments = map[string]bool{"dev": true, "staging": true}

func Wrap(next http.Handler, getenv func(string) string) (http.Handler, *Injector, error) {
	if getenv(enabledEnv) != "true" {
		return next, nil, nil
	}
	if !allowedEnvironments[strings.ToLower(getenv(appEnv))] {
		return nil, nil, errors.New("faultinject: FAULT_INJECTION_ENABLED needs APP_ENV=dev or APP_ENV=staging")
	}
	token := getenv(tokenEnv)
	if token == "" {
		return nil, nil, errors.New("faultinject: INTERNAL_SERVICE_TOKEN is required")
	}
	injector := &Injector{
		next: next, token: token, startedAt: time.Now().UTC(), now: time.Now, exit: os.Exit,
		active: map[string]fault{}, cancel: map[string]context.CancelFunc{}, held: map[*byte][]byte{},
	}
	return injector, injector, nil
}

func (i *Injector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == Path {
		i.control(w, r)
		return
	}
	if r.URL.Path == "/health" || r.URL.Path == "/metrics" {
		i.next.ServeHTTP(w, r)
		return
	}
	if delay, ok := i.current(kindLatency); ok {
		select {
		case <-time.After(time.Duration(delay) * time.Millisecond):
		case <-r.Context().Done():
			return
		}
	}
	if percent, ok := i.current(kindErrors); ok && rand.IntN(100) < percent {
		reply(w, http.StatusInternalServerError, map[string]string{"code": "INJECTED_FAULT"})
		return
	}
	i.next.ServeHTTP(w, r)
}

func (i *Injector) control(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.Header.Get(tokenHeader)), []byte(i.token)) != 1 {
		reply(w, http.StatusUnauthorized, map[string]string{"code": "INTERNAL_AUTH_REQUIRED"})
		return
	}
	if r.Method == http.MethodGet {
		limits := readLimits(os.DirFS(cgroupRoot))
		reply(w, http.StatusOK, map[string]any{
			"startedAt":        i.startedAt.Format(time.RFC3339Nano),
			"heldBytes":        i.heldBytes(),
			"cpuSeconds":       cpuSeconds(),
			"residentBytes":    residentBytes(),
			"memoryLimitBytes": limits.memoryBytes,
			"cpuLimitCores":    limits.cpuCores,
		})
		return
	}
	var cmd command
	if r.Method != http.MethodPost || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&cmd) != nil || !valid(cmd) {
		reply(w, http.StatusBadRequest, map[string]string{"code": "VALIDATION_FAILED"})
		return
	}
	switch cmd.Kind {
	case kindReset:
		i.reset()
	case kindCrash:
		time.AfterFunc(crashDelay, func() { i.exit(1) })
	default:
		i.start(cmd)
	}
	reply(w, http.StatusAccepted, map[string]string{"kind": cmd.Kind})
}

func valid(cmd command) bool {
	if cmd.Kind == kindReset || cmd.Kind == kindCrash {
		return true
	}
	limit, known := limits[cmd.Kind]
	return known && cmd.Magnitude >= 1 && cmd.Magnitude <= limit &&
		cmd.DurationSeconds >= 1 && cmd.DurationSeconds <= maxDurationSeconds
}

func (i *Injector) start(cmd command) {
	duration := time.Duration(cmd.DurationSeconds) * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), duration)
	i.mu.Lock()
	defer i.mu.Unlock()
	if stop := i.cancel[cmd.Kind]; stop != nil {
		stop()
	}
	i.cancel[cmd.Kind] = cancel
	i.active[cmd.Kind] = fault{magnitude: cmd.Magnitude, until: i.now().Add(duration)}
	switch cmd.Kind {
	case kindMemory:
		go i.hold(ctx, cmd.Magnitude)
	case kindCPU:
		for range cmd.Magnitude {
			go burn(ctx)
		}
	}
}

func (i *Injector) current(kind string) (int, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	f, ok := i.active[kind]
	if !ok || !i.now().Before(f.until) {
		return 0, false
	}
	return f.magnitude, true
}

func (i *Injector) reset() {
	i.mu.Lock()
	defer i.mu.Unlock()
	for _, stop := range i.cancel {
		stop()
	}
	clear(i.cancel)
	clear(i.active)
}

func (i *Injector) hold(ctx context.Context, megabytes int) {
	var keys []*byte
	defer func() {
		i.mu.Lock()
		for _, key := range keys {
			delete(i.held, key)
		}
		i.mu.Unlock()
		debug.FreeOSMemory()
	}()
	for range megabytes {
		if ctx.Err() != nil {
			return
		}
		chunk := make([]byte, chunkBytes)
		for offset := 0; offset < len(chunk); offset += pageBytes {
			chunk[offset] = 1
		}
		i.mu.Lock()
		i.held[&chunk[0]] = chunk
		i.mu.Unlock()
		keys = append(keys, &chunk[0])
	}
	<-ctx.Done()
}

func (i *Injector) heldBytes() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return len(i.held) * chunkBytes
}

func burn(ctx context.Context) {
	for ctx.Err() == nil {
		for spin := range 1_000_000 {
			_ = spin * spin
		}
	}
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
