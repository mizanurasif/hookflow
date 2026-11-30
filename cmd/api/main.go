package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"hookflow/internal/handler"
	"hookflow/internal/store"
	"hookflow/internal/worker"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" driver for database/sql
)

func main() {
	// ctx is cancelled when you press Ctrl+C (or the OS sends SIGTERM).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Connect to PostgreSQL. DATABASE_URL looks like
	// postgres://user:password@localhost:5432/hookflow?sslmode=disable
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		slog.Error("DATABASE_URL is not set")
		os.Exit(1)
	}
	// sql.Open only checks the URL; it does not connect yet.
	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		slog.Error("bad DATABASE_URL", "error", err)
		os.Exit(1)
	}
	defer db.Close()
	// Ping really connects, so a wrong password or a stopped database fails here, at startup.
	if err := db.PingContext(ctx); err != nil {
		slog.Error("cannot connect to database", "error", err)
		os.Exit(1)
	}
	slog.Info("database connected")

	s := store.NewPostgresStore(db)
	h := handler.New(s)

	srv := &http.Server{Addr: ":8080", Handler: h.Routes()}

	// Run the server in its own goroutine, so main can wait for Ctrl+C below.
	go func() {
		slog.Info("server starting", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server failed", "error", err)
			stop() // cancel ctx, so main shuts everything down
		}
	}()

	// Start 3 background workers. They stop when ctx is cancelled.
	// Block here until Ctrl+C AND all workers have finished their current job.
	pool := worker.NewPool(s, 3)
	pool.Run(ctx)
	slog.Info("shutting down")

	// Give running HTTP requests up to 5 seconds to finish.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("shutdown failed", "error", err)
	}
	slog.Info("stopped")
}
