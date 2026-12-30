package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/topoai/aethergate/apps/api/internal/httpapi"
	"github.com/topoai/aethergate/apps/api/internal/identity"
	"github.com/topoai/aethergate/apps/api/internal/modeldock"
	"github.com/topoai/aethergate/apps/api/internal/platform"
	postgresstorage "github.com/topoai/aethergate/apps/api/internal/storage/postgres"
	"github.com/topoai/aethergate/internal/ledger"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	repository, repositorySource, closeRepository := configureRepository(logger)
	defer closeRepository()

	options := httpapi.Options{Repository: repository, Source: repositorySource, ServiceToken: os.Getenv("AETHERGATE_ADMIN_TOKEN")}
	address := envOrDefault("AETHERGATE_API_ADDR", "127.0.0.1:8080")
	if databaseURL := strings.TrimSpace(os.Getenv("AETHERGATE_DATABASE_URL")); databaseURL != "" {
		store, accounts, dock := openServices(logger, databaseURL)
		defer store.Close()
		defer accounts.Close()
		defer dock.Close()
		options.Ledger, options.Identity, options.ModelDock = store, accounts, dock
	} else if host, _, err := net.SplitHostPort(address); err != nil || (host != "localhost" && !net.ParseIP(host).IsLoopback()) {
		// Without a database there are no accounts, so everybody would be an administrator.
		logger.Error("AETHERGATE_DATABASE_URL is required unless the API listens on localhost only", "address", address)
		os.Exit(1)
	} else {
		logger.Warn("sign-in is off: every local caller is an administrator of sample data")
		options.OpenAccess = true
	}

	server := &http.Server{
		Addr:              address,
		Handler:           httpapi.NewHandlerWithOptions(logger, options),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	shutdownContext, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		logger.Info("aethergate api listening", "address", server.Addr, "repository", repositorySource)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("api server failed", "error", err)
			os.Exit(1)
		}
	}()

	<-shutdownContext.Done()
	stop()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		logger.Error("api shutdown failed", "error", err)
		os.Exit(1)
	}
	logger.Info("aethergate api stopped")
}

func configureRepository(logger *slog.Logger) (platform.Repository, string, func()) {
	databaseURL := strings.TrimSpace(os.Getenv("AETHERGATE_DATABASE_URL"))
	if databaseURL == "" {
		logger.Warn("using development memory repository", "reason", "AETHERGATE_DATABASE_URL is empty")
		return platform.NewMemoryRepository(), "development-memory", func() {}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	repository, err := postgresstorage.Open(ctx, databaseURL)
	if err != nil {
		logger.Error("postgres repository unavailable", "error", err)
		os.Exit(1)
	}
	if strings.EqualFold(os.Getenv("AETHERGATE_AUTO_MIGRATE"), "true") {
		if err := repository.Migrate(ctx); err != nil {
			repository.Close()
			logger.Error("postgres migration failed", "error", err)
			os.Exit(1)
		}
	}
	return repository, "postgresql", repository.Close
}

func openServices(logger *slog.Logger, databaseURL string) (*ledger.Postgres, *identity.Service, *modeldock.Service) {
	fail := func(message string, err error) {
		logger.Error(message, "error", err)
		os.Exit(1)
	}
	key, err := identity.ParseKey(os.Getenv("AETHERGATE_AUTH_KEY"))
	if err != nil {
		fail("sign-in is not configured", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store, err := ledger.OpenPostgres(ctx, databaseURL, 10)
	if err != nil {
		fail("ledger unavailable", err)
	}
	accounts, err := identity.Open(ctx, databaseURL, key, logger)
	if err != nil {
		fail("accounts unavailable", err)
	}
	dock, err := modeldock.Open(ctx, databaseURL, platform.NewVaultProtector("postgresql"), os.Getenv("LITELLM_BASE_URL"), os.Getenv("LITELLM_MASTER_KEY"), logger)
	if err != nil {
		fail("ModelDock settings unavailable", err)
	}
	return store, accounts, dock
}

func envOrDefault(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
