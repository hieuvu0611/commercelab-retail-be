package db

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func silentServer(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = conn.Close() })
		}
	}()
	return "postgres://user:secret@" + listener.Addr().String() + "/db?sslmode=disable"
}

func TestWaitingForAConnectionIsBounded(t *testing.T) {
	t.Setenv(AcquireTimeoutEnvVar, "200ms")
	cfg, err := poolConfig(silentServer(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MinConns = 0
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { go pool.Close() })

	result := make(chan error, 1)
	go func() {
		_, err := pool.Acquire(context.Background())
		result <- err
	}()

	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the request is still waiting for a connection")
	}
}

func TestAnInvalidAcquireTimeoutIsRefused(t *testing.T) {
	for _, value := range []string{"0", "-1s", "soon"} {
		t.Setenv(AcquireTimeoutEnvVar, value)
		if _, err := poolConfig("postgres://u:p@127.0.0.1:1/db"); err == nil {
			t.Fatalf("%q was accepted", value)
		}
	}
}
