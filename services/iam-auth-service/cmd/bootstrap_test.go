package main

import (
	"context"
	"testing"
)

type fakeBootstrapper struct{ calls []string }

func (f *fakeBootstrapper) EnsureBootstrapAdmin(_ context.Context, email, _, _ string) (bool, error) {
	f.calls = append(f.calls, email)
	return true, nil
}

func TestBootstrapAdmin(t *testing.T) {
	cases := []struct {
		name, email, password string
		isDev                 bool
		wantCalls             int
		wantErr               bool
	}{
		{name: "unset does nothing"},
		{name: "email without password", email: "root@example.com", wantErr: true},
		{name: "password without email", password: "a-long-enough-password", wantErr: true},
		{name: "invalid email", email: "nope", password: "a-long-enough-password", wantErr: true},
		{name: "short password", email: "root@example.com", password: "short", wantErr: true},
		{name: "published password outside dev", email: "root@example.com", password: publishedDemoPassword, wantErr: true},
		{name: "published password in dev", email: "root@example.com", password: publishedDemoPassword, isDev: true, wantCalls: 1},
		{name: "valid", email: " Root@Example.com ", password: "a-long-enough-password", wantCalls: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeBootstrapper{}
			_, err := bootstrapAdmin(context.Background(), store, tc.email, tc.password, tc.isDev)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tc.wantErr)
			}
			if len(store.calls) != tc.wantCalls {
				t.Fatalf("calls = %v, want %d", store.calls, tc.wantCalls)
			}
			if tc.wantCalls == 1 && store.calls[0] != "root@example.com" {
				t.Fatalf("email not normalized: %q", store.calls[0])
			}
		})
	}
}
