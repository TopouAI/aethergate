// Command edge serves the customer-facing model API.
package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/topoai/aethergate/apps/edge/internal/edge"
	"github.com/topoai/aethergate/internal/ledger"
	"github.com/topoai/aethergate/internal/litellm"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("edge stopped", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	engine, err := litellm.NewEngine(os.Getenv("LITELLM_BASE_URL"), os.Getenv("LITELLM_EDGE_KEY"))
	if err != nil {
		return fmt.Errorf("LITELLM_BASE_URL and LITELLM_EDGE_KEY: %w", err)
	}
	store, closeStore, err := openStore(ctx, logger)
	if err != nil {
		return err
	}
	defer closeStore()

	config := edge.DefaultConfig()
	service := edge.New(logger, store, engine, config)
	go service.SweepStale(ctx, time.Minute)

	address := os.Getenv("AETHERGATE_EDGE_ADDR")
	if address == "" {
		address = "127.0.0.1:8090"
	}
	server := &http.Server{Addr: address, Handler: service.Handler(),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: time.Minute, IdleTimeout: 2 * time.Minute}
	failed := make(chan error, 1)
	go func() { failed <- server.ListenAndServe() }()
	logger.Info("aethergate edge listening", "address", address)
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	// Running calls hold money, so give them time to settle.
	shutdown, cancel := context.WithTimeout(context.Background(), config.RequestTimeout+config.DrainTimeout)
	defer cancel()
	if err := server.Shutdown(shutdown); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("shutdown: %w", err)
	}
	return nil
}

func openStore(ctx context.Context, logger *slog.Logger) (ledger.Store, func(), error) {
	if databaseURL := strings.TrimSpace(os.Getenv("AETHERGATE_DATABASE_URL")); databaseURL != "" {
		connect, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		store, err := ledger.OpenPostgres(connect, databaseURL, 50)
		if err != nil {
			return nil, nil, err
		}
		return store, store.Close, nil
	}
	if os.Getenv("AETHERGATE_EDGE_DEMO") != "true" {
		return nil, nil, errors.New("AETHERGATE_DATABASE_URL is required (or set AETHERGATE_EDGE_DEMO=true for an in-memory demo)")
	}
	store := ledger.NewMemory()
	model := os.Getenv("AETHERGATE_DEMO_MODEL")
	if model == "" {
		model = "self-hosted-model"
	}
	secret := ledger.NewID("ag_demo_")
	store.AddModel(ledger.Model{ID: model, Provider: "self-hosted", ContextWindow: 128_000, MaxOutputTokens: 8_192})
	store.AddCaller(sha256.Sum256([]byte(secret)), ledger.Caller{APIKeyID: "key_demo", OrganizationID: "org_demo", RPM: 600, TPM: 1_000_000, Models: []string{model}})
	if _, err := store.SetPrice(ctx, ledger.Price{ModelID: model, InputMicrosPerMillion: 2_000_000, CachedInputMicrosPerMillion: 500_000, OutputMicrosPerMillion: 8_000_000, CreatedBy: "demo"}); err != nil {
		return nil, nil, err
	}
	if _, err := store.Post(ctx, ledger.PostInput{OrganizationID: "org_demo", Kind: ledger.KindTopup, AmountMicros: 10_000_000, IdempotencyKey: "demo", CreatedBy: "demo"}); err != nil {
		return nil, nil, err
	}
	logger.Warn("demo mode: balances live in memory and are lost on restart", "model", model, "demo_api_key", secret)
	return store, func() {}, nil
}
