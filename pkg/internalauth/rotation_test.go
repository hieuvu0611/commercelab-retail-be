package internalauth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPreviousTokenIsAcceptedButNeverSent(t *testing.T) {
	t.Cleanup(Reset)
	if err := Configure("current-token"); err != nil {
		t.Fatal(err)
	}
	AcceptPrevious("previous-token")
	request := func(token string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set(Header, token)
		return r
	}
	if !IsValid(request("current-token")) || !IsValid(request("previous-token")) {
		t.Fatal("both tokens must be accepted during a rotation")
	}
	if IsValid(request("other-token")) || IsValid(request("")) {
		t.Fatal("unknown and empty tokens must be refused")
	}
	if Token() != "current-token" {
		t.Fatalf("outgoing calls must use the current token, got %q", Token())
	}
	if err := Configure("current-token"); err != nil {
		t.Fatal(err)
	}
	if IsValid(request("previous-token")) {
		t.Fatal("the previous token must be forgotten when the secret is configured again")
	}
}
