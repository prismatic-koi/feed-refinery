// Command feed-refinery starts the Feed Refinery service.
//
// It loads configuration from a YAML file, sets up the processing pipeline,
// and serves refined event-centric RSS feeds over HTTP. The service handles
// graceful shutdown on SIGINT/SIGTERM.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/joho/godotenv"
	"github.com/prismatic-koi/feed-refinery/internal/config"
	"github.com/prismatic-koi/feed-refinery/internal/fetch"
	"github.com/prismatic-koi/feed-refinery/internal/llm"
	"github.com/prismatic-koi/feed-refinery/internal/pipeline"
	"github.com/prismatic-koi/feed-refinery/internal/scheduler"
	"github.com/prismatic-koi/feed-refinery/internal/server"
	"github.com/prismatic-koi/feed-refinery/internal/store"
)

func main() {
	os.Exit(run())
}

func run() int {
	// Parse flags.
	configPath := flag.String("config", "config.yaml", "path to configuration file")
	flag.Parse()

	// Set up structured logging.
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	// Load .env if present — silently ignored if the file doesn't exist.
	if err := godotenv.Load(); err == nil {
		slog.Info("loaded .env file")
	}

	// Load configuration.
	cfg, err := config.Load(*configPath)
	if err != nil {
		slog.Error("failed to load config", "error", err)
		return 1
	}

	slog.Info("configuration loaded",
		"server_address", cfg.Server.Address,
		"feeds", len(cfg.Feeds),
		"storage_path", cfg.Storage.Path,
	)

	// Create root context that cancels on SIGINT or SIGTERM.
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	// Open database and run migrations.
	db, err := store.Open(ctx, cfg.Storage.Path)
	if err != nil {
		slog.Error("failed to open database", "error", err)
		return 1
	}
	defer func() {
		if err := db.Close(); err != nil {
			slog.Error("error closing database", "error", err)
		}
	}()

	slog.Info("database ready", "path", cfg.Storage.Path)

	// Build shared fetchers and LLM client.
	const httpTimeout = 30 * time.Second
	feedFetcher := fetch.NewFeedFetcher(httpTimeout)
	articleFetcher := fetch.NewArticleFetcher(httpTimeout)
	llmClient := llm.NewClient(cfg.Anthropic.APIKey, cfg.Anthropic.Model, cfg.Anthropic.MaxTokens)

	// Build per-feed processors and scheduler jobs.
	feedMeta := make([]server.FeedMeta, len(cfg.Feeds))
	jobs := make([]scheduler.FeedJob, len(cfg.Feeds))

	for i, f := range cfg.Feeds {
		retainedItems := f.EffectiveRetainedItems(cfg.Defaults.RetainedItems)
		pollInterval := f.EffectivePollInterval(cfg.Defaults.PollInterval)

		proc := pipeline.New(
			pipeline.Config{
				FeedSlug:         f.Slug,
				FeedURL:          f.URL,
				RetainedItems:    retainedItems,
				DisableDedup:     !f.EffectiveDedup(),
				SkipContentFetch: !f.EffectiveFetchContent(),
			},
			feedFetcher,
			articleFetcher,
			llmClient,
			db,
		)

		jobs[i] = scheduler.FeedJob{
			Processor: proc,
			Interval:  pollInterval,
			Slug:      f.Slug,
		}

		feedMeta[i] = server.FeedMeta{
			Slug:          f.Slug,
			Name:          f.Name,
			URL:           f.URL,
			RetainedItems: retainedItems,
			ExcludeTags:   f.ExcludeTags,
			ImageURL:      fetchFeedImageURL(ctx, feedFetcher, f.URL, f.Slug),
		}
	}

	// Start HTTP server.
	srv := server.New(cfg.Server.Address, db, feedMeta)
	if err := srv.Start(); err != nil {
		slog.Error("failed to start HTTP server", "error", err)
		return 1
	}

	// Start scheduler (runs all feeds immediately, then on their intervals).
	sched := scheduler.New(jobs)
	if err := sched.Start(ctx); err != nil {
		slog.Error("failed to start scheduler", "error", err)
		return 1
	}

	slog.Info("feed-refinery started", "address", cfg.Server.Address)

	// Block until shutdown signal.
	<-ctx.Done()

	slog.Info("shutting down", "reason", ctx.Err())

	// Stop scheduler first (waits for in-flight jobs to finish).
	sched.Stop()

	// Graceful shutdown of HTTP server with a 10-second deadline.
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("error shutting down HTTP server", "error", err)
	}

	fmt.Fprintln(os.Stderr, "feed-refinery stopped")
	return 0
}

// fetchFeedImageURL fetches the feed at feedURL and returns the image URL from
// its metadata. Returns an empty string on any error (non-fatal).
func fetchFeedImageURL(ctx context.Context, fetcher *fetch.FeedFetcher, feedURL, slug string) string {
	result, err := fetcher.FetchWithMeta(ctx, feedURL)
	if err != nil {
		slog.Warn("could not fetch feed metadata for icon", "slug", slug, "error", err)
		return ""
	}
	if result.ImageURL != "" {
		slog.Info("feed icon found", "slug", slug, "image_url", result.ImageURL)
	}
	return result.ImageURL
}
