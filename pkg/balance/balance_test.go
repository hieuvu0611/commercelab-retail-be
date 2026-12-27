package balance

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type recordingTransport struct{ hosts, names []string }

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.hosts = append(r.hosts, req.URL.Host)
	r.names = append(r.names, req.Host)
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
}

func call(t *testing.T, transport http.RoundTripper, url string) {
	t.Helper()
	res, err := transport.RoundTrip(httptest.NewRequest(http.MethodGet, url, nil))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
}

func TestRequestsRotateOverEveryAddressBehindAName(t *testing.T) {
	next := &recordingTransport{}
	transport := New(next, func(context.Context, string) ([]string, error) { return []string{"10.0.0.2", "10.0.0.1"}, nil })

	for range 4 {
		call(t, transport, "http://catalog:8081/x")
	}

	if got := strings.Join(next.hosts, " "); got != "10.0.0.1:8081 10.0.0.2:8081 10.0.0.1:8081 10.0.0.2:8081" {
		t.Fatalf("hosts = %s", got)
	}
	if next.names[0] != "catalog:8081" {
		t.Fatalf("the Host header must keep the service name, got %q", next.names[0])
	}
}

func TestANameThatCannotBeResolvedIsLeftToTheTransport(t *testing.T) {
	next := &recordingTransport{}
	transport := New(next, func(context.Context, string) ([]string, error) { return nil, errors.New("no such host") })

	call(t, transport, "http://catalog:8081/x")

	if next.hosts[0] != "catalog:8081" {
		t.Fatalf("hosts = %v", next.hosts)
	}
}

type refusingTransport struct {
	recordingTransport
	refused string
	bodies  []string
}

func (r *refusingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host == r.refused {
		r.hosts = append(r.hosts, req.URL.Host)
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, &net.OpError{Op: "dial", Err: errors.New("connection refused")}
	}
	if req.Body != nil {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		r.bodies = append(r.bodies, string(body))
	}
	return r.recordingTransport.RoundTrip(req)
}

func TestAReplicaThatRefusesConnectionsIsSkippedWithoutLosingTheBody(t *testing.T) {
	next := &refusingTransport{refused: "10.0.0.1:8081"}
	transport := New(next, func(context.Context, string) ([]string, error) { return []string{"10.0.0.1", "10.0.0.2"}, nil })
	request := httptest.NewRequest(http.MethodPost, "http://catalog:8081/x", strings.NewReader("payload"))

	res, err := transport.RoundTrip(request)

	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if strings.Join(next.bodies, "|") != "payload" || next.hosts[len(next.hosts)-1] != "10.0.0.2:8081" {
		t.Fatalf("hosts = %v bodies = %q", next.hosts, next.bodies)
	}
}

type hangingUntilCancelled struct{ calls int }

func (h *hangingUntilCancelled) RoundTrip(req *http.Request) (*http.Response, error) {
	h.calls++
	<-req.Context().Done()
	return nil, &net.OpError{Op: "read", Err: req.Context().Err()}
}

func twoReplicas(next http.RoundTripper, ready probe) *transport {
	balanced := New(next, func(context.Context, string) ([]string, error) { return []string{"10.0.0.1", "10.0.0.2"}, nil }).(*transport)
	balanced.ready = ready
	return balanced
}

func (t *transport) finishProbe(tb testing.TB, host string) {
	tb.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		t.mu.Lock()
		current := t.entries[host]
		if current != nil && !current.probing {
			current.expires = time.Time{}
			t.mu.Unlock()
			return
		}
		t.mu.Unlock()
		time.Sleep(time.Millisecond)
	}
	tb.Fatal("the probe never finished")
}

func hostsOf(t *testing.T, transport *transport, next *recordingTransport, calls int) string {
	t.Helper()
	next.hosts = nil
	for range calls {
		call(t, transport, "http://catalog:8081/x")
	}
	return strings.Join(next.hosts, " ")
}

func TestAReplicaThatStopsBeingReadyIsAvoidedUntilItIsReadyAgain(t *testing.T) {
	next := &recordingTransport{}
	frozen := make(chan bool, 1)
	frozen <- true
	transport := twoReplicas(next, func(address string) bool {
		isFrozen := <-frozen
		frozen <- isFrozen
		return !isFrozen || address != "10.0.0.1:8081"
	})

	call(t, transport, "http://catalog:8081/x")
	transport.finishProbe(t, "catalog")
	if got := hostsOf(t, transport, next, 4); strings.Contains(got, "10.0.0.1") {
		t.Fatalf("a frozen replica still receives requests: %s", got)
	}

	<-frozen
	frozen <- false
	transport.finishProbe(t, "catalog")
	call(t, transport, "http://catalog:8081/x")
	transport.finishProbe(t, "catalog")
	if got := hostsOf(t, transport, next, 4); strings.Count(got, "10.0.0.1:8081") != 2 {
		t.Fatalf("a recovered replica must be used again: %s", got)
	}
}

func TestEveryReplicaIsUsedWhenNoneIsReady(t *testing.T) {
	next := &recordingTransport{}
	transport := twoReplicas(next, func(string) bool { return false })
	call(t, transport, "http://catalog:8081/x")
	transport.finishProbe(t, "catalog")

	if got := hostsOf(t, transport, next, 2); !strings.Contains(got, "10.0.0.1") || !strings.Contains(got, "10.0.0.2") {
		t.Fatalf("hosts = %s", got)
	}
}

func TestARefusedReplicaIsNotDialledAgainForTheNextRequest(t *testing.T) {
	next := &refusingTransport{refused: "10.0.0.1:8081"}
	transport := twoReplicas(next, func(string) bool { return true })
	transport.entries["catalog"] = &entry{addresses: []string{"10.0.0.1", "10.0.0.2"}, avoided: map[string]bool{"10.0.0.1": false, "10.0.0.2": false},
		expires: time.Now().Add(time.Hour)}

	for range 3 {
		call(t, transport, "http://catalog:8081/x")
	}

	if refused := strings.Count(strings.Join(next.hosts, " "), "10.0.0.1:8081"); refused != 1 {
		t.Fatalf("the refusing replica was dialled %d times: %v", refused, next.hosts)
	}
}

func TestARequestThatTimedOutIsNeverSentTwice(t *testing.T) {
	next := &hangingUntilCancelled{}
	transport := twoReplicas(next, func(string) bool { return true })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	request := httptest.NewRequest(http.MethodPost, "http://catalog:8081/orders", strings.NewReader("order")).WithContext(ctx)

	if _, err := transport.RoundTrip(request); err == nil {
		t.Fatal("expected a timeout")
	}
	if next.calls != 1 {
		t.Fatalf("the order was sent %d times", next.calls)
	}
}

func TestOnlyA503OrSilenceMeansNotReady(t *testing.T) {
	for status, want := range map[int]bool{http.StatusOK: true, http.StatusNotFound: true, http.StatusServiceUnavailable: false} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		address := strings.TrimPrefix(server.URL, "http://")
		if got := probeReady(time.Second)(address); got != want {
			t.Errorf("status %d: ready = %v, want %v", status, got, want)
		}
		server.Close()
		if probeReady(time.Second)(address) {
			t.Error("a closed port must not be ready")
		}
	}
}

func TestOneSlowReadinessAnswerDoesNotTakeAReplicaOut(t *testing.T) {
	var asked int
	transport := twoReplicas(&recordingTransport{}, func(string) bool { asked++; return asked > 1 })

	if !transport.isReady("10.0.0.1:8081") || asked != 2 {
		t.Fatalf("asked %d times", asked)
	}
}
