//go:build integration

package migrate

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
)

func privateSchema(t *testing.T) (*pgx.Conn, string, string) {
	t.Helper()
	dsn, err := url.Parse(os.Getenv("DATABASE_URL_ORDERS"))
	if err != nil || dsn.Host == "" {
		t.Skip("DATABASE_URL_ORDERS is not set; run `make test-integration`")
	}
	password := os.Getenv("POSTGRES_PASSWORD")
	if password == "" {
		password = "postgres_password"
	}
	dsn.User = url.UserPassword("postgres", password)
	schema := fmt.Sprintf("migrate_it_%d", time.Now().UnixNano())
	query := dsn.Query()
	query.Set("search_path", schema)
	dsn.RawQuery = query.Encode()
	conn, err := pgx.Connect(context.Background(), dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(context.Background(), "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		_ = conn.Close(context.Background())
	})
	return conn, dsn.String(), schema
}

func TestConcurrentRunnersApplyEachMigrationOnce(t *testing.T) {
	_, dsn, _ := privateSchema(t)
	fsys := fstest.MapFS{"00001_init.sql": {Data: []byte("-- +goose Up\nCREATE TABLE things (id int);\nSELECT pg_sleep(1);\n")}}
	var group sync.WaitGroup
	applied := make([]int, 2)
	errs := make([]error, 2)
	for i := range applied {
		group.Add(1)
		go func() {
			defer group.Done()
			results, err := Up(context.Background(), dsn, fsys)
			applied[i], errs[i] = len(results), err
		}()
	}
	group.Wait()
	if errs[0] != nil || errs[1] != nil || applied[0]+applied[1] != 1 {
		t.Fatalf("applied = %v, errors = %v", applied, errs)
	}
}

func TestBlockedDDLFailsInsteadOfHanging(t *testing.T) {
	conn, dsn, _ := privateSchema(t)
	ctx := context.Background()
	if _, err := conn.Exec(ctx, "CREATE TABLE things (id int)"); err != nil {
		t.Fatal(err)
	}
	holder, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(ctx)
	if _, err := holder.Exec(ctx, "BEGIN; LOCK TABLE things IN ACCESS SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	t.Setenv(LockTimeoutEnvVar, "500ms")
	bounded, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	fsys := fstest.MapFS{"00001_alter.sql": {Data: []byte("-- +goose Up\nALTER TABLE things ADD COLUMN name text;\n")}}
	started := time.Now()
	if _, err := Up(bounded, dsn, fsys); err == nil {
		t.Fatal("expected the blocked DDL to fail")
	}
	if time.Since(started) > 10*time.Second {
		t.Fatalf("waited %s for the table lock", time.Since(started))
	}
}
