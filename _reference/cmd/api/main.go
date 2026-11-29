package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"hookflow/internal/handler"
	"hookflow/internal/store"
	"hookflow/internal/worker"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	port := getEnv("PORT", "8080")

	// Cancelled on Ctrl+C / SIGTERM.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Prototype: everything lives in memory (slices). Data is lost on restart.
	s := store.NewMemoryStore()
	h := handler.New(s)
	pool := worker.NewPool(s, 3, logger)

	var wg sync.WaitGroup
	wg.Go(func() { pool.Run(ctx) })

	srv := &http.Server{Addr: ":" + port, Handler: h.Routes(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		logger.Info("http server starting", "port", port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server failed", "error", err)
			stop()
		}
	}()

	<-ctx.Done()
	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	wg.Wait() // wait for workers to finish their current job
}

func getEnv(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return fallback
}
