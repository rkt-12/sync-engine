// Command server runs the sync engine's HTTP/WebSocket server. See
// docs/architecture.md for the overall system this wires together.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"sync-engine/internal/api"
	"sync-engine/internal/logging"
	"sync-engine/internal/metrics"
	"sync-engine/internal/store"
	"sync-engine/internal/sync"
)

const (
	defaultAddr          = ":8080"
	defaultRoomGrace     = 30 * time.Second
	defaultSnapshotEvery = 1000 // persisted operations between snapshots of a document
	shutdownGracePeriod  = 10 * time.Second
	migrationsDir        = "migrations"
)

func main() {
	logger, err := logging.New(os.Stderr, os.Getenv("LOG_LEVEL"), os.Getenv("LOG_FORMAT"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "sync-engine:", err)
		os.Exit(2)
	}
	slog.SetDefault(logger)

	if err := run(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://postgres:postgres@localhost:5432/sync_engine?sslmode=disable"
	}
	addr := os.Getenv("SERVER_ADDR")
	if addr == "" {
		addr = defaultAddr
	}

	// Opt-in profiling on its own loopback listener; see pprof.go.
	if pprofAddr := os.Getenv("PPROF_ADDR"); pprofAddr != "" {
		defer startPprof(pprofAddr)()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := store.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()

	if err := store.Migrate(ctx, pool, os.DirFS(migrationsDir)); err != nil {
		return err
	}

	opStore := store.NewOperationStore(pool)
	docStore := store.NewDocumentStore(pool)
	snapStore := store.NewSnapshotStore(pool)
	reg := metrics.NewRegistry()
	reg.RegisterRuntime()
	syncServer := sync.NewServer(opStore, docStore, defaultRoomGrace,
		sync.WithSnapshots(snapStore, defaultSnapshotEvery),
		sync.WithHistory(opStore),
		sync.WithMetrics(sync.NewMetrics(reg)),
	)
	sync.RegisterGauges(reg, syncServer)

	// logging.Mux so the access log and the metrics see which route pattern served a request.
	mux := logging.NewMux()
	mux.HandleFunc("/ws", syncServer.ServeWS)
	mux.HandleFunc("/metrics", reg.Handler().ServeHTTP)
	api.New(docStore, opStore, snapStore, syncServer.Rooms).Register(mux)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	})

	httpServer := &http.Server{
		Addr:    addr,
		Handler: logging.AccessLog(withCORS(mux), reg.HTTPObserver()),
	}

	serveErr := make(chan error, 1)
	go func() {
		slog.Info("server listening", "addr", addr)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	select {
	case err := <-serveErr:
		return err
	case sig := <-sigCh:
		slog.Info("shutting down gracefully", "signal", sig.String())
	}

	// Graceful shutdown (project brief, Section 6): close every live
	// WebSocket connection cleanly, then stop accepting new HTTP
	// connections, both bounded by shutdownGracePeriod.
	syncServer.Connections.Shutdown("server shutting down")

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), shutdownGracePeriod)
	defer shutdownCancel()
	return httpServer.Shutdown(shutdownCtx)
}

// withCORS allows the Next.js dev server (a different origin in local
// development) to open a WebSocket connection. Origin validation itself
// still happens in the WebSocket upgrader (see internal/sync/server.go)
// -- this only affects the HTTP-level preflight/headers, not the
// upgrade's own origin check.
func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions { // preflight for the JSON POSTs of the REST API
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
