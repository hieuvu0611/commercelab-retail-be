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
