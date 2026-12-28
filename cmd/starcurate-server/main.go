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

	"github.com/andreassag/starcurate/internal/config"
	"github.com/andreassag/starcurate/internal/github"
	"github.com/andreassag/starcurate/internal/httpapi"
	"github.com/andreassag/starcurate/internal/llm"
	"github.com/andreassag/starcurate/internal/pipeline"
	"github.com/andreassag/starcurate/internal/store"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: parseLogLevel(os.Getenv("LOG_LEVEL"))}))
	slog.SetDefault(logger)

	cfg, err := config.LoadFromEnv(config.DefaultStateBackendServe)
	if err != nil {
		logger.Error("configuration error", "err", err)
		os.Exit(1)
	}
	if err := cfg.ValidateServerAuth(); err != nil {
		logger.Error("authentication configuration error", "err", err)
		os.Exit(1)
	}

	var st store.Store
	if cfg.StateBackend == "file" {
		st = store.NewFileStore(cfg.StateFile)
	} else {
		st = store.NewS3Store(store.S3Config{
			Endpoint:  cfg.S3Endpoint,
			Region:    cfg.S3Region,
			Bucket:    cfg.S3Bucket,
			Key:       cfg.S3Key,
			AccessKey: cfg.S3AccessKey,
			SecretKey: cfg.S3SecretKey,
			PathStyle: cfg.S3PathStyle,
		})
	}

	provider, err := llm.NewBatchProvider(llm.ProviderConfig{
		BaseURL:         cfg.LLMBaseURL,
		APIKey:          cfg.LLMAPIKey,
		Model:           cfg.LLMModel,
		MaxPayloadBytes: cfg.LLMMaxPayloadBytes,
		RPM:             cfg.LLMRPM,
	})
	if err != nil {
		logger.Error("failed initializing LLM batch provider", "err", err)
		os.Exit(1)
	}

	gh := github.NewClient(cfg.GitHubAPIURL, cfg.GitHubToken, nil)
	runner := pipeline.New(cfg, gh, st, provider, logger)
	api := httpapi.New(runner, provider.Name(), cfg.TriggerAuthToken, cfg.AllowUnauthenticated, logger)

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           api.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	logger.Info("starting starcurate-server", "provider", provider.Name(), "model", provider.Model(), "config", cfg)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("http server error", "err", err)
		os.Exit(1)
	}
}

func parseLogLevel(lvl string) slog.Level {
	switch lvl {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
