// Package scheduler provides cron-based per-feed polling.
//
// Each feed is registered as an independent cron job that fires on its
// configured interval.  The scheduler also supports an immediate "run all"
// call so feeds are processed once on startup before the first cron tick.
package scheduler

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/prismatic-koi/feed-refinery/internal/pipeline"
)

// FeedJob describes a single scheduled feed processing job.
type FeedJob struct {
	// Processor is the pipeline.Processor to execute on each tick.
	Processor *pipeline.Processor
	// Interval is how often the feed should be polled.
	Interval time.Duration
	// Slug is used for logging only.
	Slug string
}

// Scheduler manages per-feed cron jobs.
type Scheduler struct {
	cron   *cron.Cron
	jobs   []FeedJob
	logger *slog.Logger
}

// New creates a Scheduler with the given feed jobs.
func New(jobs []FeedJob) *Scheduler {
	c := cron.New(
		// Use a seconds-resolution clock so that sub-minute intervals work in
		// tests, but regular minute-based spec strings also work fine.
		cron.WithSeconds(),
		cron.WithLogger(cron.DiscardLogger),
	)
	return &Scheduler{
		cron:   c,
		jobs:   jobs,
		logger: slog.Default().With("component", "scheduler"),
	}
}

// Start registers all feed jobs with the cron runner and starts it. It then
// immediately runs all feeds once so results are available before the first
// scheduled tick. Errors from individual feeds are logged but do not abort
// other feeds.
//
// Start is non-blocking; use Stop to shut the scheduler down.
func (s *Scheduler) Start(ctx context.Context) error {
	for _, job := range s.jobs {
		job := job // capture
		spec := intervalToSpec(job.Interval)
		if _, err := s.cron.AddFunc(spec, func() {
			s.runFeed(ctx, job)
		}); err != nil {
			return fmt.Errorf("registering cron job for feed %q: %w", job.Slug, err)
		}
		s.logger.Info("feed scheduled",
			"slug", job.Slug,
			"interval", job.Interval,
			"spec", spec,
		)
	}

	s.cron.Start()

	// Run all feeds immediately in the background so the output feeds are
	// populated before the first cron tick fires.
	go func() {
		s.logger.Info("running initial feed sweep")
		for _, job := range s.jobs {
			job := job
			s.runFeed(ctx, job)
		}
		s.logger.Info("initial feed sweep complete")
	}()

	return nil
}

// Stop gracefully stops the scheduler, waiting for any in-progress jobs to
// complete.
func (s *Scheduler) Stop() {
	s.logger.Info("stopping scheduler")
	stopCtx := s.cron.Stop()
	<-stopCtx.Done()
	s.logger.Info("scheduler stopped")
}

// runFeed executes the pipeline for a single feed, logging errors.
func (s *Scheduler) runFeed(ctx context.Context, job FeedJob) {
	// Don't start a new run if the context is already cancelled.
	if ctx.Err() != nil {
		return
	}

	s.logger.Debug("starting feed run", "slug", job.Slug)
	if err := job.Processor.Run(ctx); err != nil {
		s.logger.Error("feed run failed", "slug", job.Slug, "error", err)
	}
}

// intervalToSpec converts a time.Duration into a cron spec string suitable for
// the seconds-resolution cron parser.  For intervals that are a whole number
// of minutes, it uses the standard `*/N * * * * *` (every-N-seconds) form.
// This avoids the minute-granularity limitation of standard cron.
func intervalToSpec(d time.Duration) string {
	secs := int(d.Seconds())
	if secs < 60 {
		secs = 60 // minimum 1-minute interval
	}
	return fmt.Sprintf("@every %ds", secs)
}
