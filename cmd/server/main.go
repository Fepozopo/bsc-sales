// Command server serves BSC Sales Explorer locally from an existing private SQLite database.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/access"
	"github.com/Fepozopo/bsc-sales/internal/web"
	_ "modernc.org/sqlite" // Register the pure-Go SQLite driver with database/sql.
)

const (
	localAddress = "127.0.0.1:8080"
	slowRequest  = time.Second
)

// main reads the required database flag and serves until interrupted.
func main() {
	database := flag.String("database", "", "path to an existing, migrated private SQLite database")
	accessDB := flag.String("access-db", "", "path to the separate Google account and session database")
	preview := flag.Bool("local-preview", false, "allow unauthenticated reports on loopback only")
	flag.Parse()
	if *database == "" || (*accessDB == "" && !*preview) || (*accessDB != "" && *preview) || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(ctx, *database, *accessDB, logger); err != nil {
		logger.Error("server_failed", "error", err)
		os.Exit(1)
	}
}

// run serves read-only reports on loopback until ctx is canceled and writes
// operational events to logger. An empty accessDB selects local preview mode.
func run(ctx context.Context, database, accessDB string, logger *slog.Logger) (err error) {
	db, err := openDatabase(ctx, database)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close reporting database: %w", closeErr))
		}
	}()

	var handler http.Handler
	mux := http.NewServeMux()
	startURL := "http://localhost:8080 (Google sign-in)"
	if accessDB == "" {
		handler = web.NewPreviewHandler(db)
		mux.Handle("127.0.0.1/", handler)
		startURL = "http://127.0.0.1:8080 (local preview; no sign-in)"
	} else {
		clientID, secret := os.Getenv("GOOGLE_CLIENT_ID"), os.Getenv("GOOGLE_CLIENT_SECRET")
		if clientID == "" || secret == "" {
			return errors.New("set GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET for Google sign-in")
		}
		store, openErr := access.Open(ctx, accessDB)
		if openErr != nil {
			return fmt.Errorf("open access database: %w", openErr)
		}
		defer func() { err = errors.Join(err, store.Close()) }()
		handler, err = web.WithGoogleSignIn(ctx, web.NewHandler(db), store, clientID, secret)
		if err != nil {
			return fmt.Errorf("configure Google sign-in: %w", err)
		}
	}
	// A browser visiting a different hostname must not get loopback reports.
	mux.Handle("localhost/", handler)
	listener, err := net.Listen("tcp4", localAddress)
	if err != nil {
		return err
	}
	server := &http.Server{
		Handler:           web.WithRequestLogging(mux, logger, slowRequest),
		ReadHeaderTimeout: 5 * time.Second,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
	}
	stopped := make(chan error, 1)
	logger.Info("server_started", "url", startURL)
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
		logger.Info("server_stopped")
		return nil
	}
}

// openDatabase opens an existing owner-only SQLite file and checks that it has
// the reporting schema. The caller closes the returned pool.
func openDatabase(ctx context.Context, filename string) (*sql.DB, error) {
	path, err := filepath.Abs(filename)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("access reporting database: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("reporting database must be a regular file with owner-only permissions")
	}

	// The SQLite driver opens read-only and applies the busy timeout per connection,
	// so reports can wait briefly for an importer holding the database lock.
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("open reporting database: %w", err)
	}
	var hasScopes bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM order_sales_sources)`).Scan(&hasScopes); err != nil {
		return nil, errors.Join(fmt.Errorf("read reporting schema; use a database migrated with Goose: %w", err), db.Close())
	}
	return db, nil
}
