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

// main reads the database flags and either checks the files or serves until interrupted.
func main() {
	database := flag.String("database", "", "path to an existing, migrated private SQLite database")
	accessDB := flag.String("access-db", "", "path to the separate Cloudflare Access approval database")
	preview := flag.Bool("local-preview", false, "allow unauthenticated reports on loopback only")
	checkDatabases := flag.Bool("check-databases", false, "check both database files without serving; may upgrade the access schema")
	flag.Parse()
	if *database == "" || (*accessDB == "" && !*preview) || (*accessDB != "" && *preview) ||
		(*checkDatabases && *preview) || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(ctx, *database, *accessDB, *checkDatabases, logger); err != nil {
		logger.Error("server_failed", "error", err)
		os.Exit(1)
	}
}

// run opens the reporting database and, outside preview mode, the access database
// and configures a private Hot Sheet cache in the checkout.
// When checkDatabases is true, it returns before configuring Access or listening.
// Otherwise it serves on loopback until ctx is canceled and logs operational events.
func run(ctx context.Context, database, accessDB string, checkDatabases bool, logger *slog.Logger) (err error) {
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
	mode := "cloudflare-access"
	if accessDB == "" {
		preview := web.NewPreviewHandler(db)
		mux := http.NewServeMux()
		// Reject other Host values in unauthenticated preview.
		mux.Handle("127.0.0.1/", preview)
		mux.Handle("localhost/", preview)
		handler = mux
		mode = "local-preview"
	} else {
		store, openErr := access.Open(ctx, accessDB)
		if openErr != nil {
			return fmt.Errorf("open access database: %w", openErr)
		}
		defer func() { err = errors.Join(err, store.Close()) }()
		if checkDatabases {
			// Exercise the approvals and grants query as well as opening the store.
			if _, err := store.ListAccounts(ctx); err != nil {
				return fmt.Errorf("read access approvals and grants: %w", err)
			}
			return nil
		}
		databasePath, err := filepath.Abs(database)
		if err != nil {
			return fmt.Errorf("resolve Hot Sheet cache database path: %w", err)
		}
		cacheDir := "hot-sheets"
		databaseDir := filepath.Dir(databasePath)
		if filepath.Base(databaseDir) == ".local" {
			// Services using the checkout's standard data directory may start
			// from a different working directory.
			cacheDir = filepath.Join(filepath.Dir(databaseDir), cacheDir)
		}
		cache := web.HotSheetCache{Directory: cacheDir, DatabasePath: databasePath}
		handler, err = web.WithCloudflareAccess(ctx, web.NewHandler(db, cache), store,
			os.Getenv("CF_ACCESS_TEAM_DOMAIN"), os.Getenv("CF_ACCESS_AUD"))
		if err != nil {
			return fmt.Errorf("configure Cloudflare Access: %w", err)
		}
	}
	listener, err := net.Listen("tcp4", localAddress)
	if err != nil {
		return err
	}
	server := &http.Server{
		Handler:           web.WithRequestLogging(handler, logger, slowRequest),
		ReadHeaderTimeout: 5 * time.Second,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
	}
	stopped := make(chan error, 1)
	logger.Info("server_started", "origin", "http://"+localAddress, "mode", mode)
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
