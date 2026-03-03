// Package server implements the HTTP server that serves event-centric RSS feeds
// and operational endpoints.
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/gorilla/feeds"
	"github.com/prismatic-koi/feed-refinery/internal/pipeline"
	"github.com/prismatic-koi/feed-refinery/internal/store"
)

// FeedMeta holds the display metadata for a configured feed.
type FeedMeta struct {
	// Slug is the URL slug, e.g. "ars-technica".
	Slug string
	// Name is the human-readable feed name, e.g. "Ars Technica".
	Name string
	// URL is the source RSS/Atom URL.
	URL string
	// RetainedItems is how many events to include in the output feed.
	RetainedItems int
	// ExcludeTags is a list of tags; events tagged with any of these are
	// excluded from the output feed.
	ExcludeTags []string
	// ImageURL is the channel image or Atom icon URL from the upstream feed,
	// passed through to the output RSS <image> element.
	ImageURL string
}

// Server is the HTTP server for feed-refinery.
type Server struct {
	httpServer *http.Server
	store      store.Store
	feedMeta   []FeedMeta
	logger     *slog.Logger
}

// New creates a Server wired to the given store and feed metadata, but does
// not start listening yet.
func New(address string, st store.Store, feedMeta []FeedMeta) *Server {
	s := &Server{
		store:    st,
		feedMeta: feedMeta,
		logger:   slog.Default().With("component", "server"),
	}

	r := chi.NewRouter()

	// Middleware: request logging and recovery from panics.
	r.Use(middleware.Recoverer)
	r.Use(s.logRequests)

	// Routes.
	r.Get("/health", s.handleHealth)
	r.Get("/", s.handleIndex)
	r.Get("/feeds/{slug}.xml", s.handleFeed)

	s.httpServer = &http.Server{
		Addr:              address,
		Handler:           r,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	return s
}

// Start begins listening for connections. It returns after the listener has
// been bound so callers can be sure the port is open before proceeding.
func (s *Server) Start() error {
	ln, err := net.Listen("tcp", s.httpServer.Addr)
	if err != nil {
		return fmt.Errorf("binding %s: %w", s.httpServer.Addr, err)
	}
	s.logger.Info("HTTP server listening", "address", ln.Addr().String())
	go func() {
		if err := s.httpServer.Serve(ln); err != nil && err != http.ErrServerClosed {
			s.logger.Error("HTTP server error", "error", err)
		}
	}()
	return nil
}

// Shutdown gracefully stops the server, waiting for in-flight requests to
// finish up to the deadline imposed by ctx.
func (s *Server) Shutdown(ctx context.Context) error {
	s.logger.Info("shutting down HTTP server")
	return s.httpServer.Shutdown(ctx)
}

// ---------------------------------------------------------------------------
// Handlers
// ---------------------------------------------------------------------------

// handleHealth returns a simple JSON health response.
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

// handleIndex returns a plain-text index listing available feed URLs.
func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")

	var sb strings.Builder
	sb.WriteString("feed-refinery\n\n")
	sb.WriteString("Available feeds:\n")
	for _, fm := range s.feedMeta {
		sb.WriteString(fmt.Sprintf("  %-30s /feeds/%s.xml\n", fm.Name, fm.Slug))
	}
	sb.WriteString("\nHealth: /health\n")

	_, _ = w.Write([]byte(sb.String()))
}

// handleFeed generates and serves the RSS feed for the given slug.
func (s *Server) handleFeed(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")

	meta, ok := s.findFeedMeta(slug)
	if !ok {
		http.Error(w, "feed not found", http.StatusNotFound)
		return
	}

	rss, err := s.buildFeed(r.Context(), meta)
	if err != nil {
		s.logger.Error("failed to build feed", "slug", slug, "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(rss))
}

// ---------------------------------------------------------------------------
// Feed generation
// ---------------------------------------------------------------------------

// buildFeed queries the events table and returns a valid RSS 2.0 XML string.
func (s *Server) buildFeed(ctx context.Context, meta FeedMeta) (string, error) {
	// Fetch more events than needed to allow for tag-based exclusions.
	fetchLimit := meta.RetainedItems
	if len(meta.ExcludeTags) > 0 {
		fetchLimit = meta.RetainedItems * 3
	}
	events, err := s.store.EventsForFeed(ctx, meta.Slug, fetchLimit)
	if err != nil {
		return "", fmt.Errorf("querying events for feed %s: %w", meta.Slug, err)
	}

	// Build exclusion set for O(1) lookup.
	excludeSet := make(map[string]struct{}, len(meta.ExcludeTags))
	for _, t := range meta.ExcludeTags {
		excludeSet[t] = struct{}{}
	}

	feed := &feeds.Feed{
		Title:       meta.Name + " (refined)",
		Link:        &feeds.Link{Href: meta.URL},
		Description: "Event-centric refined feed — deduplicated and distilled by feed-refinery",
		Updated:     time.Now(),
	}
	if meta.ImageURL != "" {
		feed.Image = &feeds.Image{
			Url:   meta.ImageURL,
			Title: meta.Name,
			Link:  meta.URL,
		}
	}

	for _, ev := range events {
		if len(excludeSet) > 0 {
			excluded := false
			for _, tag := range ev.Tags {
				if _, ok := excludeSet[tag]; ok {
					excluded = true
					break
				}
			}
			if excluded {
				continue
			}
		}

		item, err := eventToItem(ev)
		if err != nil {
			// Log and skip malformed events rather than aborting the whole feed.
			s.logger.Warn("skipping malformed event",
				"event_id", ev.ID,
				"event_key", ev.EventKey,
				"error", err,
			)
			continue
		}
		feed.Items = append(feed.Items, item)
		if len(feed.Items) >= meta.RetainedItems {
			break
		}
	}

	rss, err := feed.ToRss()
	if err != nil {
		return "", fmt.Errorf("rendering RSS for %s: %w", meta.Slug, err)
	}
	return rss, nil
}

// eventToItem converts a store.Event into a gorilla/feeds Item.
// The item description is the structured summary rendered as readable text.
func eventToItem(ev store.Event) (*feeds.Item, error) {
	description, err := renderSummary(ev.Summary, ev.Tags)
	if err != nil {
		return nil, fmt.Errorf("rendering summary: %w", err)
	}

	return &feeds.Item{
		Id:          fmt.Sprintf("%s:%s", ev.FeedSlug, ev.EventKey),
		Title:       ev.EventTitle,
		Link:        &feeds.Link{Href: ev.LatestLink},
		Description: description,
		Created:     ev.FirstSeen,
		Updated:     ev.LastUpdated,
	}, nil
}

// renderSummary converts the JSON-encoded ArticleSummary stored in
// events.summary into an HTML string suitable for an RSS description field.
func renderSummary(summaryJSON string, tags []string) (string, error) {
	// Attempt to parse as the canonical ArticleSummary shape.
	var s pipeline.ArticleSummary
	if err := json.Unmarshal([]byte(summaryJSON), &s); err != nil {
		// If it doesn't parse, fall back to the raw JSON as a code block —
		// better than returning an error and dropping the item.
		return "<pre>" + htmlEscape(summaryJSON) + "</pre>", nil
	}

	var sb strings.Builder

	if s.Summary != "" {
		sb.WriteString("<p>")
		sb.WriteString(htmlEscape(s.Summary))
		sb.WriteString("</p>")
	}

	if len(s.KeyFacts) > 0 {
		sb.WriteString("<p><strong>Key facts</strong></p><ul>")
		for _, f := range s.KeyFacts {
			sb.WriteString("<li>")
			sb.WriteString(htmlEscape(f))
			sb.WriteString("</li>")
		}
		sb.WriteString("</ul>")
	}

	if len(s.Implications) > 0 {
		sb.WriteString("<p><strong>Implications</strong></p><ul>")
		for _, imp := range s.Implications {
			sb.WriteString("<li>")
			sb.WriteString(htmlEscape(imp))
			sb.WriteString("</li>")
		}
		sb.WriteString("</ul>")
	}

	if len(tags) > 0 {
		sb.WriteString("<p><strong>Tags</strong></p><ul>")
		for _, tag := range tags {
			sb.WriteString("<li>")
			sb.WriteString(htmlEscape(tag))
			sb.WriteString("</li>")
		}
		sb.WriteString("</ul>")
	}

	return sb.String(), nil
}

// htmlEscape escapes the five characters that must be escaped in HTML/XML text.
func htmlEscape(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	s = strings.ReplaceAll(s, `"`, "&quot;")
	s = strings.ReplaceAll(s, "'", "&#39;")
	return s
}

// ---------------------------------------------------------------------------
// Middleware
// ---------------------------------------------------------------------------

// logRequests is a minimal structured-logging middleware.
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r)
		s.logger.Info("http request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", ww.Status(),
			"bytes", ww.BytesWritten(),
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// findFeedMeta returns the FeedMeta for the given slug, or false if not found.
func (s *Server) findFeedMeta(slug string) (FeedMeta, bool) {
	for _, fm := range s.feedMeta {
		if fm.Slug == slug {
			return fm, true
		}
	}
	return FeedMeta{}, false
}
