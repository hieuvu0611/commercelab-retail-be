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

const cacheFor = 2 * time.Second

type Lookup func(ctx context.Context, host string) ([]string, error)

type entry struct {
	addresses []string
	expires   time.Time
	next      int
}

type transport struct {
	next    http.RoundTripper
	lookup  Lookup
	mu      sync.Mutex
	entries map[string]*entry
}

func New(next http.RoundTripper, lookup Lookup) http.RoundTripper {
	if lookup == nil {
		lookup = net.DefaultResolver.LookupHost
	}
	return &transport{next: next, lookup: lookup, entries: map[string]*entry{}}
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	host, port := req.URL.Hostname(), req.URL.Port()
	if req.URL.Scheme != "http" || port == "" || net.ParseIP(host) != nil {
		return t.next.RoundTrip(req)
	}
	var lastError error
	for attempt, attempts := 0, 1; attempt < attempts; attempt++ {
		address, known := t.pick(req.Context(), host)
		if address == "" {
			break
		}
		attempts = max(attempts, known)
		response, err := t.next.RoundTrip(routedTo(req, net.JoinHostPort(address, port)))
		if failure := (*net.OpError)(nil); !errors.As(err, &failure) || failure.Op != "dial" {
			return response, err
		}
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

func (t *transport) pick(ctx context.Context, host string) (string, int) {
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
		turn := 0
		if current != nil {
			turn = current.next
		}
		current = &entry{addresses: addresses, expires: time.Now().Add(cacheFor), next: turn}
		t.entries[host] = current
	}
	address := current.addresses[current.next%len(current.addresses)]
	current.next++
	return address, len(current.addresses)
}
