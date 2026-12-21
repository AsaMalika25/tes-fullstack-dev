package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"example.com/bulk-document-service/internal/docproc"
	"example.com/bulk-document-service/internal/httpapi"
	"example.com/bulk-document-service/internal/principal"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	repo := docproc.NewMemoryRepository()
	var client docproc.PrincipalClient = principal.DemoClient{}
	if endpoint := os.Getenv("PRINCIPAL_URL"); endpoint != "" {
		httpClient, err := principal.NewHTTPClient(endpoint)
		if err != nil {
			return err
		}
		client = httpClient
	}
	service := docproc.NewService(repo, client) // ONE service shared by every handler.
	addr := "127.0.0.1:8080"
	srv := &http.Server{Addr: addr, Handler: httpapi.NewHandler(service, repo), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 35 * time.Second, IdleTimeout: 60 * time.Second, BaseContext: func(_ net.Listener) context.Context { return ctx }}
	failed := make(chan error, 1)
	go func() { failed <- srv.ListenAndServe() }()
	slog.Info("server ready", "address", "http://"+addr, "storage", "memory (resets on exit)", "principal_demo", os.Getenv("PRINCIPAL_URL") == "")
	select {
	case err := <-failed:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			_ = srv.Close()
			return err
		}
		err := <-failed
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
