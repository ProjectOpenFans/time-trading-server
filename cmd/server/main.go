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
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"time-trading-server/internal/a2a"
	"time-trading-server/internal/agent"
	"time-trading-server/internal/apiconsole"
	"time-trading-server/internal/auth"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/conversation"
	"time-trading-server/internal/discovery"
	"time-trading-server/internal/files"
	"time-trading-server/internal/httpapi"
	"time-trading-server/internal/inspiration"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/sellerprofile"
	"time-trading-server/internal/sqlite"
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
	apiConsole := flag.Bool("api-console", false, "start the API Console at /api-console with in-memory test data")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, *addr, dbPath, *secureCookie, *apiConsole); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, addr, dbPath string, secureCookie, apiConsole bool) error {
	if apiConsole {
		if dbPath != "" {
			return errors.New("-api-console uses an in-memory database and cannot be combined with -db")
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

type application struct {
	http.Handler
	files        *files.Service
	scoring      *discovery.Worker
	negotiations *a2a.Worker
	rooms        *conversation.Service
}

func newHandler(ctx context.Context, db *sql.DB, secureCookie, apiConsole bool, store *files.COS) (*application, error) {
	return newHandlerWithCatalog(ctx, db, secureCookie, apiConsole, store, agent.LoadCatalog)
}

func newHandlerWithCatalog(ctx context.Context, db *sql.DB, secureCookie, apiConsole bool, store *files.COS, load func(*agent.Registry) (*agent.Catalog, error)) (*application, error) {
	accounts := auth.NewService(db)
	profiles := profile.NewService(db)
	rotate := true
	if value, set := os.LookupEnv("DISCOVERY_DAILY_ROTATION"); set {
		var err error
		rotate, err = strconv.ParseBool(value)
		if err != nil {
			return nil, fmt.Errorf("DISCOVERY_DAILY_ROTATION: %w", err)
		}
	}
	profiles.SetDailyRotation(rotate)
	calendars := calendar.NewService(db)
	bookings := booking.NewService(db, calendars)
	requests := buyrequest.NewService(db, calendars)
	registry := agent.NewRegistry(profiles, time.Now)
	registry.BindBuyRequests(requests)
	catalog, err := load(registry)
	if err != nil {
		return nil, fmt.Errorf("load agent catalog: %w", err)
	}
	conversations := conversation.NewService(db)
	router := httpapi.NewRouterWithConversations(db, accounts, profiles, calendars, bookings, requests, conversations, secureCookie)
	client, err := llm.NewClient(os.Getenv("LLM_BASE_URL"), os.Getenv("LLM_API_KEY"), os.Getenv("LLM_MODEL"))
	var objects files.Store
	if store != nil {
		objects = store
	}
	uploads := files.New(db, objects, apiConsole)
	httpapi.RegisterFiles(router, accounts, uploads)
	if apiConsole {
		if err != nil {
			return nil, err
		}
		httpapi.RegisterConsoleLLM(router, accounts, client)
		httpapi.RegisterConsolePayment(router, accounts, bookings)
		if err := apiconsole.Enable(ctx, db, router, accounts, profiles, calendars, bookings, requests, conversations, store); err != nil {
			return nil, err
		}
	}
	var scoring *discovery.Worker
	var sceneClient *agent.Client
	var runtime *agent.Runtime
	if err != nil {
		log.Printf("conversation agent unavailable: %v", err)
	} else {
		runtime = agent.NewRuntime(catalog, client)
		conversations.UseAgents(runtime)
		sceneClient = runtime.ForActor(agent.Actor{})
		if strings.TrimSpace(os.Getenv("LLM_API_KEY")) != "" {
			scoring = discovery.NewWorker(db, sceneClient)
		}
	}
	httpapi.RegisterProfileCommands(router, accounts, sellerprofile.NewCommands(db, runtime))
	httpapi.RegisterInspirations(router, accounts, inspiration.New(profiles, calendars, sceneClient))
	return &application{Handler: router, files: uploads, scoring: scoring, rooms: conversations, negotiations: a2a.NewWorker(db, runtime, bookings)}, nil
}

func configuredCOS() (*files.COS, error) {
	bucket, region := os.Getenv("COS_BUCKET"), os.Getenv("COS_REGION")
	id, key, token := os.Getenv("COS_SECRET_ID"), os.Getenv("COS_SECRET_KEY"), os.Getenv("COS_SESSION_TOKEN")
	if bucket == "" && region == "" && id == "" && key == "" && token == "" {
		return nil, nil
	}
	return files.NewCOS(bucket, region, id, key, token)
}

func serve(ctx context.Context, addr string, db *sql.DB, secureCookie, apiConsole bool) error {
	if err := booking.ProcessDeadlines(ctx, db, time.Now()); err != nil {
		return fmt.Errorf("process booking deadlines: %w", err)
	}
	if err := conversation.PruneSellerSessions(ctx, db, time.Now()); err != nil {
		return fmt.Errorf("prune seller sessions: %w", err)
	}
	store, err := configuredCOS()
	if err != nil {
		return err
	}
	handler, err := newHandler(ctx, db, secureCookie, apiConsole, store)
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

	cleanupCtx, stopCleanup := context.WithCancel(ctx)
	var workers sync.WaitGroup
	workers.Go(func() { handler.negotiations.Run(cleanupCtx) })
	if strings.TrimSpace(os.Getenv("LLM_API_KEY")) != "" {
		workers.Go(func() { handler.rooms.RunRoomReports(cleanupCtx) })
	}
	if handler.scoring != nil {
		workers.Go(func() { handler.scoring.Run(cleanupCtx) })
	}
	workers.Go(func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case now := <-ticker.C:
				if err := conversation.PruneSellerSessions(cleanupCtx, db, now); err != nil && cleanupCtx.Err() == nil {
					log.Printf("prune seller sessions: %v", err)
				}
				if err := handler.files.Prune(cleanupCtx); err != nil && cleanupCtx.Err() == nil {
					log.Printf("prune files: %v", err)
				}
			case <-cleanupCtx.Done():
				return
			}
		}
	})
	defer func() {
		stopCleanup()
		workers.Wait()
	}()
	bookingDeadlines := time.NewTicker(time.Second)
	defer bookingDeadlines.Stop()
	for {
		select {
		case now := <-bookingDeadlines.C:
			if err := booking.ProcessDeadlines(ctx, db, now); err != nil && ctx.Err() == nil {
				log.Printf("process booking deadlines: %v", err)
			}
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
}
