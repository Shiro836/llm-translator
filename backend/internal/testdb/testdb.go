//go:build integration || e2e

// Package testdb starts a throwaway Postgres (pgvector) container and applies
// the goose migrations. Only compiled with `-tags integration`.
package testdb

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/forsen/llm_translator/cfg"
	"github.com/forsen/llm_translator/internal/storage"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

var (
	once    sync.Once
	connURL string
	startEr error
)

// migrationsDir resolves backend/migrations relative to this file.
func migrationsDir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "migrations")
}

// start launches one container per test binary and migrates it.
func start(t testing.TB) string {
	t.Helper()
	once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		c, err := tcpostgres.Run(ctx, "pgvector/pgvector:pg18",
			tcpostgres.WithDatabase("test"),
			tcpostgres.WithUsername("test"),
			tcpostgres.WithPassword("test"),
			tcpostgres.BasicWaitStrategies(),
			tcpostgres.WithSQLDriver("pgx"),
		)
		if err != nil {
			startEr = fmt.Errorf("start postgres container: %w", err)
			return
		}
		url, err := c.ConnectionString(ctx, "sslmode=disable")
		if err != nil {
			startEr = fmt.Errorf("connection string: %w", err)
			return
		}
		sqldb, err := sql.Open("pgx", url)
		if err != nil {
			startEr = err
			return
		}
		defer sqldb.Close()
		if err := goose.RunContext(ctx, "up", sqldb, migrationsDir()); err != nil {
			startEr = fmt.Errorf("migrate: %w", err)
			return
		}
		connURL = url
	})
	if startEr != nil {
		t.Fatalf("testdb: %v", startEr)
	}
	return connURL
}

// New returns a connected *storage.DB against the migrated test container.
// The schema is shared across tests in a binary; tests must use fresh UUIDs
// and not depend on table-wide state.
func New(t testing.TB) *storage.DB {
	t.Helper()
	url := start(t)
	ctx := context.Background()
	db, err := storage.New(ctx, &cfg.Database{URL: url, MaxOpenConns: 8, MaxIdleConns: 2})
	if err != nil {
		t.Fatalf("testdb: connect: %v", err)
	}
	t.Cleanup(db.Close)
	return db
}
