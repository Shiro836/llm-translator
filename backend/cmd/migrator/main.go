package main

import (
	"context"
	"database/sql"
	"flag"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/forsen/llm_translator/cfg"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))

	var cfgPath string
	flag.StringVar(&cfgPath, "config", "cfg/cfg.yaml", "config file path")
	flag.Parse()

	cmd := flag.Arg(0)
	if cmd == "" {
		cmd = "up"
	}

	c, err := cfg.Load(cfgPath)
	if err != nil {
		slog.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	db, err := sql.Open("pgx", c.Database.URL)
	if err != nil {
		slog.Error("failed to open database", "error", err)
		os.Exit(1)
	}
	defer db.Close()

	ctx := context.Background()

	if cmd == "test-fixtures" {
		runSQL(ctx, db, filepath.Join(filepath.Dir(c.Database.MigrationsDir), "test_fixtures.sql"))
		return
	}

	if cmd == "fixtures" {
		runSQL(ctx, db, filepath.Join(filepath.Dir(c.Database.MigrationsDir), "fixtures.sql"))
		return
	}

	if err := goose.RunContext(ctx, cmd, db, c.Database.MigrationsDir, flag.Args()[1:]...); err != nil {
		slog.Error("migration failed", "cmd", cmd, "error", err)
		os.Exit(1)
	}
}

func runSQL(ctx context.Context, db *sql.DB, path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		slog.Error("read sql file", "path", path, "error", err)
		os.Exit(1)
	}

	if _, err := db.ExecContext(ctx, string(data)); err != nil {
		slog.Error("exec sql file", "path", path, "error", err)
		os.Exit(1)
	}

	slog.Info("applied", "path", path)
}
