//go:build integration

package pgstore

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"canarylab/internal/store"
	"canarylab/internal/store/storetest"
)

// One container for the package; each test gets its own database so state never leaks.
var (
	adminURL string
	dbCount  atomic.Int32
)

func TestMain(m *testing.M) {
	ctx := context.Background()
	c, err := postgres.Run(ctx, "postgres:18-alpine",
		postgres.WithDatabase("app"), postgres.WithUsername("app"), postgres.WithPassword("app"),
		postgres.BasicWaitStrategies(),
		testcontainers.WithWaitStrategy(wait.ForListeningPort("5432/tcp")))
	if err != nil {
		if c != nil {
			_ = c.Terminate(ctx)
		}
		fmt.Println("start postgres:", err)
		os.Exit(1)
	}
	adminURL, err = c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		_ = c.Terminate(ctx)
		fmt.Println("connection string:", err)
		os.Exit(1)
	}
	code := m.Run()
	_ = c.Terminate(ctx)
	os.Exit(code)
}

func newStore(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	admin, err := New(ctx, adminURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	// The name comes from our own counter, never from input, so concatenating it into the statement is safe.
	name := fmt.Sprintf("t%d", dbCount.Add(1))
	if _, err := admin.pool.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(adminURL)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	s, err := New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestContract(t *testing.T) {
	storetest.Run(t, func(t *testing.T) store.Store { return newStore(t) })
}

func sqlState(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

func TestSchemaConstraints(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `INSERT INTO exposures (user_id, experiment_id, variant) VALUES ('u1','e1','A')`); err != nil {
		t.Fatal(err)
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO exposures (user_id, experiment_id, variant) VALUES ('u1','e1','B')`)
	if got := sqlState(err); got != "23505" {
		t.Errorf("duplicate exposure: SQLSTATE %q, want 23505 (%v)", got, err)
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO conversions (user_id, experiment_id) VALUES ('nobody','e1')`)
	if got := sqlState(err); got != "23503" {
		t.Errorf("conversion without exposure: SQLSTATE %q, want 23503 (%v)", got, err)
	}
}
