// Command demo serves BSC Sales Explorer with a fresh synthetic database.
package main

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/salesdb"
	_ "modernc.org/sqlite" // Register the pure-Go SQLite driver with database/sql.
)

const demoAddress = "127.0.0.1:8080"

//go:embed seed.sql
var seedSQL string

// main runs the demo until interrupted and reports startup or serving errors.
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

// run serves the demo on IPv4 loopback until cancellation and returns any server
// or database cleanup errors.
func run(ctx context.Context) (err error) {
	dir, err := os.MkdirTemp("", "bsc-sales-demo-")
	if err != nil {
		return err
	}
	defer func() {
		if removeErr := os.RemoveAll(dir); removeErr != nil {
			err = errors.Join(err, fmt.Errorf("remove demo directory: %w", removeErr))
		}
	}()

	db, err := openDemoDB(ctx, dir, "db/migrations")
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close demo database: %w", closeErr))
		}
	}()

	listener, err := net.Listen("tcp4", demoAddress)
	if err != nil {
		return err
	}
	server := &http.Server{
		Handler:           newSite(salesdb.New(db)),
		ReadHeaderTimeout: 5 * time.Second,
	}
	stopped := make(chan error, 1)
	log.Printf("BSC Sales Explorer demo: http://%s", listener.Addr())
	go func() {
		stopped <- server.Serve(listener)
	}()
	select {
	case err := <-stopped:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			return errors.Join(err, server.Close())
		}
		return nil
	}
}

// openDemoDB migrates and seeds a new SQLite file in dir and returns its open pool.
// It closes the pool if seeding fails; otherwise the caller owns the pool and directory.
func openDemoDB(ctx context.Context, dir, migrations string) (*sql.DB, error) {
	path := filepath.Join(dir, "demo.sqlite")
	// Exclusive creation makes an existing database an error before Goose can open it.
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}

	// Goose applies the same migration files that sqlc uses to infer the schema.
	migrate := exec.CommandContext(ctx, "goose", "-dir", migrations, "-env=none", "sqlite3", path, "up")
	if output, err := migrate.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("apply demo migrations with Goose: %w\n%s", err, output)
	}

	// The driver applies _pragma values on every connection opened by the pool.
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	if err := seedDemo(ctx, db); err != nil {
		seedErr := fmt.Errorf("seed demo database: %w", err)
		if closeErr := db.Close(); closeErr != nil {
			return nil, errors.Join(seedErr, fmt.Errorf("close demo database: %w", closeErr))
		}
		return nil, seedErr
	}
	return db, nil
}

// seedDemo enables persistent WAL mode and loads the fictional records atomically,
// returning any load or rollback error.
func seedDemo(ctx context.Context, db *sql.DB) (err error) {
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode = WAL").Scan(&mode); err != nil {
		return err
	}
	if mode != "wal" {
		return fmt.Errorf("expected SQLite WAL mode, got %q", mode)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		// The transaction may already have committed or rolled back on cancellation.
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, fmt.Errorf("roll back demo seed: %w", rollbackErr))
		}
	}()
	// The SQLite driver executes all statements in the embedded fixture script.
	if _, err := tx.ExecContext(ctx, seedSQL); err != nil {
		return err
	}
	return tx.Commit()
}
