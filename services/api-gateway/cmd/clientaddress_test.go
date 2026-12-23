package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/auth"
	"github.com/hieuvu0611/commercelab-retail-be/services/api-gateway/internal/proxy"
)

func forwardedAddress(t *testing.T, trusted, peer string, headers ...string) string {
	t.Helper()
	prefixes, err := parseTrustedProxies(trusted)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	rt := proxy.NewRouter(proxy.DefaultTargetsFromEnv())
	var seen string
	rt.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seen = req.Header.Get("X-Forwarded-For")
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusOK)
		return rec.Result(), nil
	})
	r := httptest.NewRequest(http.MethodGet, "/api/v1/products", nil)
	r.RemoteAddr = peer
	for _, value := range headers {
		r.Header.Add("X-Forwarded-For", value)
	}
	withClientAddress(prefixes, NewServer(rt, false)).ServeHTTP(httptest.NewRecorder(), r)
	return seen
}

func TestClientAddressSentUpstream(t *testing.T) {
	tests := []struct {
		name    string
		trusted string
		peer    string
		headers []string
		want    string
	}{
		{"no trusted list ignores the header", "", "198.51.100.7:4000", []string{"203.0.113.9"}, "198.51.100.7"},
		{"untrusted peer ignores the header", "10.0.0.1/32", "198.51.100.7:4000", []string{"203.0.113.9"}, "198.51.100.7"},
		{"trusted peer uses the rightmost untrusted entry", "10.0.0.0/8", "10.0.0.1:4000", []string{"192.0.2.1, 203.0.113.9, 10.0.0.2"}, "203.0.113.9"},
		{"all header lines are read", "10.0.0.0/8", "10.0.0.1:4000", []string{"192.0.2.1", "203.0.113.9"}, "203.0.113.9"},
		{"trusted peer without a header", "10.0.0.0/8", "10.0.0.1:4000", nil, "10.0.0.1"},
		{"trusted peer with an unparsable header", "10.0.0.0/8", "10.0.0.1:4000", []string{"not-an-address"}, "10.0.0.1"},
		{"only trusted entries fall back to the peer", "10.0.0.0/8", "10.0.0.1:4000", []string{"10.0.0.2"}, "10.0.0.1"},
		{"IPv4-mapped peer matches an IPv4 prefix", "10.0.0.0/8", "[::ffff:10.0.0.1]:4000", []string{"203.0.113.9"}, "203.0.113.9"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := forwardedAddress(t, tc.trusted, tc.peer, tc.headers...); got != tc.want {
				t.Fatalf("upstream address = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTrustedProxiesRejectsABadEntry(t *testing.T) {
	if _, err := parseTrustedProxies("10.0.0.0/8, nonsense"); err == nil || !strings.Contains(err.Error(), "nonsense") {
		t.Fatalf("err = %v, want one naming the bad entry", err)
	}
}

func TestGatewayMessagesAreEnglish(t *testing.T) {
	gw := newGateway(t)
	token := tokenFor(t, auth.Identity{UserID: "user-lan", Roles: []string{"CUSTOMER"}})
	rec := gw.do(http.MethodGet, "/nowhere", token, nil, "")
	if !strings.Contains(rec.Body.String(), "No service handles the path /nowhere") {
		t.Fatalf("body = %s", rec.Body.String())
	}
}
