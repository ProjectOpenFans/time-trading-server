package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/auth"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/httpapi"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/sqlite"
	"time-trading-server/internal/testui"
)

const defaultDBPath = "data/time-trading.db"

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "HTTP listen address")
	var dbPath string
	flag.Func("db", "SQLite file for normal startup (default "+defaultDBPath+")", func(path string) error {
		if path == "" {
			return errors.New("database path must not be empty")
		}
		dbPath = path
		return nil
	})
	secureCookie := flag.Bool("secure-cookie", false, "require HTTPS for the session cookie")
	testUI := flag.Bool("test-ui", false, "start with in-memory test data and the manual page at /test-ui")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, *addr, dbPath, *secureCookie, *testUI); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, addr, dbPath string, secureCookie, testUI bool) error {
	if testUI {
		if dbPath != "" {
			return errors.New("-test-ui uses an in-memory database and cannot be combined with -db")
		}
		return sqlite.WithMemory(ctx, func(db *sql.DB) error {
			return serve(ctx, addr, db, secureCookie, true)
		})
	}
	if dbPath == "" {
		dbPath = defaultDBPath
	}
	db, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	return serve(ctx, addr, db, secureCookie, false)
}

func newHandler(ctx context.Context, db *sql.DB, secureCookie, testUI bool) (http.Handler, error) {
	return newHandlerWithCatalog(ctx, db, secureCookie, testUI, agent.LoadCatalog)
}

func newHandlerWithCatalog(ctx context.Context, db *sql.DB, secureCookie, testUI bool, load func(*agent.Registry) (*agent.Catalog, error)) (http.Handler, error) {
	accounts := auth.NewService(db)
	profiles := profile.NewService(db)
	if _, err := load(agent.NewRegistry(profiles, time.Now)); err != nil {
		return nil, fmt.Errorf("load agent catalog: %w", err)
	}
	calendars := calendar.NewService(db)
	bookings := booking.NewService(db, calendars)
	router := httpapi.NewRouter(db, accounts, profiles, calendars, bookings, secureCookie)
	if testUI {
		client, err := llm.NewClient(os.Getenv("LLM_BASE_URL"), os.Getenv("LLM_API_KEY"), os.Getenv("LLM_MODEL"))
		if err != nil {
			return nil, err
		}
		httpapi.RegisterTestLLM(router, accounts, client)
		if err := testui.Enable(ctx, router, accounts, profiles, calendars, bookings); err != nil {
			return nil, err
		}
	}
	return router, nil
}

func serve(ctx context.Context, addr string, db *sql.DB, secureCookie, testUI bool) error {
	handler, err := newHandler(ctx, db, secureCookie, testUI)
	if err != nil {
		return err
	}
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}
	log.Printf("listening on %s", listener.Addr())

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- server.Serve(listener)
	}()

	select {
	case err := <-serveErr:
		return fmt.Errorf("serve HTTP: %w", err)
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			server.Close()
			return fmt.Errorf("shut down HTTP: %w", err)
		}
		return nil
	}
}
