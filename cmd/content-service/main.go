package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"hiromuraki.dev/content-service/internal/auth"
	"hiromuraki.dev/content-service/internal/blob"
	"hiromuraki.dev/content-service/internal/config"
	"hiromuraki.dev/content-service/internal/httpapi"
	"hiromuraki.dev/content-service/internal/logging"
	"hiromuraki.dev/content-service/internal/media"
	"hiromuraki.dev/content-service/internal/repo"
)

const (
	exitFailure         = 1
	exitShutdownTimeout = 254
	shutdownTimeout     = 5 * time.Second
)

// version is overridden at build time with -X main.version=... .
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	logger := logging.New(os.Stdout, "content-service")

	cfg, err := loadConfig(args)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		logger.Error("configuration load failed", "error", err)
		return exitFailure
	}

	tokens, err := auth.Load(cfg.DataDir)
	if err != nil {
		logger.Error("auth configuration load failed", "error", err)
		return exitFailure
	}

	repository := repo.New(cfg.S3)
	mediaClient, err := media.NewClient(cfg.MediaServiceURL)
	if err != nil {
		logger.Error("configure media client failed", "error", err)
		return exitFailure
	}
	service := blob.NewService(repository, mediaClient)
	handler := httpapi.New(cfg, service, tokens, logger)

	server := &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadTimeout:       10 * time.Minute,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	listener, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		logger.Error("listen failed", "addr", cfg.Addr, "error", err)
		return exitFailure
	}

	signalCh := make(chan os.Signal, 1)
	signal.Notify(signalCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signalCh)

	errCh := make(chan error, 1)
	go func() { errCh <- server.Serve(listener) }()
	logger.Info("server started", "addr", listener.Addr().String(), "data_dir", cfg.DataDir, "media_service_url", cfg.MediaServiceURL, "version", version, "start_at", time.Now())

	select {
	case err := <-errCh:
		logger.Error("server failed", "error", err)

		return exitFailure
	case sig := <-signalCh:
		signal.Stop(signalCh)
		name := signalName(sig)
		logger.Info("shutdown signal received", "signal", name)

		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		shutdownErr := server.Shutdown(shutdownCtx)
		cancel()
		if shutdownErr != nil {
			logger.Error("server shutdown failed", "error", shutdownErr)
			_ = server.Close()

			return exitShutdownTimeout
		}

		logger.Info("server shutdown", "signal", name, "stop_at", time.Now())
		return 0
	}
}

func loadConfig(args []string) (config.Config, error) {
	cfg, err := config.Load(args...)
	if err != nil {
		return cfg, err
	}
	if err := os.Unsetenv("S3_SECRET_KEY"); err != nil {
		return config.Config{}, fmt.Errorf("unset S3_SECRET_KEY: %w", err)
	}
	return cfg, nil
}

func signalName(sig os.Signal) string {
	switch sig {
	case os.Interrupt:
		return "SIGINT"
	case syscall.SIGTERM:
		return "SIGTERM"
	default:
		return sig.String()
	}
}
