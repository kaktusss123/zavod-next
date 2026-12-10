package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

var (
	migratedTemplateOnce  sync.Once
	migratedTemplateBytes []byte
	migratedTemplateErr   error
)

func loadMigratedTemplate() ([]byte, error) {
	migratedTemplateOnce.Do(func() {
		dir, err := os.MkdirTemp("", "zavod-store-template-*")
		if err != nil {
			migratedTemplateErr = fmt.Errorf("create template temp dir: %w", err)
			return
		}
		defer func() { _ = os.RemoveAll(dir) }()

		tplPath := filepath.Join(dir, "template.sqlite")
		writerDSN, _, err := buildDSNs(tplPath)
		if err != nil {
			migratedTemplateErr = fmt.Errorf("build template DSN: %w", err)
			return
		}

		dbConn, err := sql.Open("sqlite", writerDSN)
		if err != nil {
			migratedTemplateErr = fmt.Errorf("open template db: %w", err)
			return
		}
		dbConn.SetMaxOpenConns(1)
		dbConn.SetMaxIdleConns(1)

		ctx := context.Background()
		if err := dbConn.PingContext(ctx); err != nil {
			_ = dbConn.Close()
			migratedTemplateErr = fmt.Errorf("ping template db: %w", err)
			return
		}
		if err := runMigrations(ctx, dbConn); err != nil {
			_ = dbConn.Close()
			migratedTemplateErr = fmt.Errorf("migrate template db: %w", err)
			return
		}
		if _, err := dbConn.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
			_ = dbConn.Close()
			migratedTemplateErr = fmt.Errorf("checkpoint template db: %w", err)
			return
		}
		if err := dbConn.Close(); err != nil {
			migratedTemplateErr = fmt.Errorf("close template db: %w", err)
			return
		}

		data, err := os.ReadFile(tplPath)
		if err != nil {
			migratedTemplateErr = fmt.Errorf("read template db: %w", err)
			return
		}
		migratedTemplateBytes = data
	})
	return migratedTemplateBytes, migratedTemplateErr
}

// SeedMigratedDB writes a once-migrated empty SQLite database to path if path
// does not already exist. Tests call this before Open to avoid re-running all
// Goose DDL migrations per test case while keeping identical schema state.
func SeedMigratedDB(path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat db path %q: %w", path, err)
	}

	data, err := loadMigratedTemplate()
	if err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create db directory %q: %w", dir, err)
		}
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write seeded db %q: %w", path, err)
	}
	return nil
}

// OpenSeeded seeds path from the once-migrated template when it does not exist
// yet, then opens it via Open. Intended for tests that do not test migrations.
func OpenSeeded(ctx context.Context, path string, opts ...Option) (*Store, error) {
	if err := SeedMigratedDB(path); err != nil {
		return nil, err
	}
	return Open(ctx, path, opts...)
}
