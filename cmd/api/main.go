package main

import (
	"context"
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
)

func main() {
	// ctx is cancelled when you press Ctrl+C (or the OS sends SIGTERM).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// All data lives in memory for now, so it is lost on restart.
	s := store.NewMemoryStore()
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
