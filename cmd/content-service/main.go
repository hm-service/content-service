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
	"path/filepath"
	"syscall"
	"time"

	"hiromuraki.dev/content-service/internal/blob"
	"hiromuraki.dev/content-service/internal/cache"
	"hiromuraki.dev/content-service/internal/config"
	"hiromuraki.dev/content-service/internal/datadir"
	"hiromuraki.dev/content-service/internal/httpapi"
	"hiromuraki.dev/content-service/internal/logging"
	"hiromuraki.dev/content-service/internal/media"
	"hiromuraki.dev/content-service/internal/repo"
	"hiromuraki.dev/content-service/internal/sign"
)

const (
	exitFailure         = 1
	exitShutdownTimeout = 254
	exitCleanupFailed   = 255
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

	if err := datadir.Prepare(cfg.DataDir); err != nil {
		logger.Error("prepare data directory failed", "error", err)
		return exitFailure
	}

	store, err := cache.Open(filepath.Join(cfg.DataDir, "cache.db"))
	if err != nil {
		logger.Error("open cache failed", "error", err)
		return exitFailure
	}
	closeStore := func() bool {
		if err := store.Close(); err != nil {
			logger.Error("close cache failed", "error", err)
			return false
		}
		return true
	}

	repository := repo.New(cfg.DataDir, store)
	mediaClient, err := media.NewClient(cfg.MediaServiceURL)
	if err != nil {
		logger.Error("configure media client failed", "error", err)
		_ = closeStore()
		return exitFailure
	}
	service := blob.NewService(repository, store, mediaClient)
	handler := httpapi.New(cfg, service, sign.New(cfg.SignatureKey), logger)

	server := &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	listener, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		logger.Error("listen failed", "addr", cfg.Addr, "error", err)
		_ = closeStore()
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
		if !closeStore() {
			return exitCleanupFailed
		}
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
			if !closeStore() {
				return exitCleanupFailed
			}
			return exitShutdownTimeout
		}
		if !closeStore() {
			return exitCleanupFailed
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
	if err := os.Unsetenv("URL_SIGNATURE_KEY"); err != nil {
		return config.Config{}, fmt.Errorf("unset URL_SIGNATURE_KEY: %w", err)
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
