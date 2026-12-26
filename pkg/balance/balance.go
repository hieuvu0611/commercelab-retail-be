package balance

import (
	"context"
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
	address := t.pick(req.Context(), host)
	if address == "" {
		return t.next.RoundTrip(req)
	}
	routed := req.Clone(req.Context())
	if routed.Host == "" {
		routed.Host = req.URL.Host
	}
	routed.URL.Host = net.JoinHostPort(address, port)
	return t.next.RoundTrip(routed)
}

func (t *transport) pick(ctx context.Context, host string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	current := t.entries[host]
	if current == nil || time.Now().After(current.expires) {
		addresses, err := t.lookup(ctx, host)
		if err != nil || len(addresses) == 0 {
			delete(t.entries, host)
			return ""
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
	return address
}
