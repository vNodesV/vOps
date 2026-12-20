package db

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// DB is a thin wrapper around *sql.DB providing vOps-specific queries.
type DB struct {
	*sql.DB
}

// Open creates or opens the SQLite database at path, enables WAL mode,
// runs schema migrations, and returns a ready-to-use *DB.
func Open(path string) (*DB, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("db: create dir %s: %w", dir, err)
	}

	// modernc.org/sqlite applies PRAGMAs via repeated "_pragma=name(value)"
	// query params. mattn-style "_journal_mode=..." params are silently ignored.
	dsn := path + "?_pragma=busy_timeout(30000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-64000)&_pragma=foreign_keys(on)"
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("db: open %s: %w", path, err)
	}

	// WAL mode allows concurrent readers; allow up to 10 connections.
	// busy_timeout=30000 covers long-running ingest writes against other writers.
	sqlDB.SetMaxOpenConns(10)
	sqlDB.SetMaxIdleConns(5)

	if err := Migrate(sqlDB); err != nil {
		sqlDB.Close()
		return nil, err
	}

	return &DB{sqlDB}, nil
}

// Close releases the underlying database connection.
func (d *DB) Close() error {
	return d.DB.Close()
}
