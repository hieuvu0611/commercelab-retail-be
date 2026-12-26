package balance

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"
)

const (
	cacheFor      = time.Second
	probeTimeout  = time.Second
	readyPath     = "/ready"
	probeAttempts = 2
)

type Lookup func(ctx context.Context, host string) ([]string, error)

type probe func(address string) bool

type entry struct {
	addresses []string
	expires   time.Time
	next      int
	avoided   map[string]bool
	probing   bool
}

type transport struct {
	next    http.RoundTripper
	lookup  Lookup
	ready   probe
	mu      sync.Mutex
	entries map[string]*entry
}

func New(next http.RoundTripper, lookup Lookup) http.RoundTripper {
	if lookup == nil {
		lookup = net.DefaultResolver.LookupHost
	}
	return &transport{next: next, lookup: lookup, ready: probeReady(probeTimeout), entries: map[string]*entry{}}
}

func probeReady(timeout time.Duration) probe {
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{DisableKeepAlives: true}}
	return func(address string) bool {
		response, err := client.Get("http://" + address + readyPath)
		if err != nil {
			return false
		}
		_ = response.Body.Close()
		return response.StatusCode != http.StatusServiceUnavailable
	}
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	host, port := req.URL.Hostname(), req.URL.Port()
	if req.URL.Scheme != "http" || port == "" || net.ParseIP(host) != nil {
		return t.next.RoundTrip(req)
	}
	var lastError error
	for attempt, attempts := 0, 1; attempt < attempts; attempt++ {
		address, known := t.pick(req.Context(), host, port)
		if address == "" {
			break
		}
		attempts = max(attempts, known)
		response, err := t.next.RoundTrip(routedTo(req, net.JoinHostPort(address, port)))
		if failure := (*net.OpError)(nil); !errors.As(err, &failure) || failure.Op != "dial" {
			return response, err
		}
		if req.Context().Err() != nil {
			return nil, err
		}
		t.avoid(host, address)
		lastError = err
	}
	if lastError != nil {
		return nil, lastError
	}
	return t.next.RoundTrip(req)
}

type reusableBody struct{ io.ReadCloser }

func (reusableBody) Close() error { return nil }

func routedTo(req *http.Request, address string) *http.Request {
	routed := req.Clone(req.Context())
	if routed.Host == "" {
		routed.Host = req.URL.Host
	}
	routed.URL.Host = address
	if req.Body != nil && req.Body != http.NoBody {
		routed.Body = reusableBody{req.Body}
	}
	return routed
}

func (t *transport) pick(ctx context.Context, host, port string) (string, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	current := t.entries[host]
	if current == nil || time.Now().After(current.expires) {
		addresses, err := t.lookup(ctx, host)
		if err != nil || len(addresses) == 0 {
			delete(t.entries, host)
			return "", 0
		}
		slices.Sort(addresses)
		if current == nil {
			current = &entry{}
			t.entries[host] = current
		}
		current.refresh(addresses)
		t.probeAll(current, port)
	}
	usable := current.usable()
	address := usable[current.next%len(usable)]
	current.next++
	return address, len(current.addresses)
}

func (e *entry) refresh(addresses []string) {
	avoided := make(map[string]bool, len(addresses))
	for _, address := range addresses {
		avoided[address] = e.avoided[address]
	}
	e.addresses, e.avoided, e.expires = addresses, avoided, time.Now().Add(cacheFor)
}

func (e *entry) usable() []string {
	usable := make([]string, 0, len(e.addresses))
	for _, address := range e.addresses {
		if !e.avoided[address] {
			usable = append(usable, address)
		}
	}
	if len(usable) == 0 {
		return e.addresses
	}
	return usable
}

func (e *entry) mark(address string, avoided bool) {
	if _, known := e.avoided[address]; known {
		e.avoided[address] = avoided
	}
}

func (t *transport) avoid(host, address string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if current := t.entries[host]; current != nil {
		current.mark(address, true)
	}
}

func (t *transport) isReady(address string) bool {
	for range probeAttempts {
		if t.ready(address) {
			return true
		}
	}
	return false
}

func (t *transport) probeAll(current *entry, port string) {
	if len(current.addresses) < 2 || current.probing {
		return
	}
	current.probing = true
	addresses := slices.Clone(current.addresses)
	go func() {
		results := make([]bool, len(addresses))
		var pending sync.WaitGroup
		for index, address := range addresses {
			pending.Go(func() { results[index] = t.isReady(net.JoinHostPort(address, port)) })
		}
		pending.Wait()
		t.mu.Lock()
		defer t.mu.Unlock()
		for index, address := range addresses {
			current.mark(address, !results[index])
		}
		current.probing = false
	}()
}
