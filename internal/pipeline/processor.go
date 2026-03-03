// Package pipeline orchestrates the per-feed processing pipeline:
// fetch feed items → filter already-seen → fetch article text → classify with
// LLM → dedup against existing events → persist to store.
package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/prismatic-koi/feed-refinery/internal/fetch"
	"github.com/prismatic-koi/feed-refinery/internal/llm"
	"github.com/prismatic-koi/feed-refinery/internal/store"
)

const (
	// recentEventKeyLimit is the maximum number of recent event keys sent to
	// the LLM as context for event-key reuse.
	recentEventKeyLimit = 50

	// defaultWorkers is the number of concurrent article-processing goroutines
	// used when concurrency is not specified.
	defaultWorkers = 3
)

// ArticleSummary is the JSON structure stored in events.summary.  It carries
// the living summary produced by the classify step and updated by the dedup
// step.
type ArticleSummary struct {
	Headline     string   `json:"headline"`
	Summary      string   `json:"summary"`
	KeyFacts     []string `json:"key_facts"`
	Implications []string `json:"implications"`
}

// Config holds the per-processor settings derived from a FeedConfig.
type Config struct {
	// FeedSlug is the unique identifier for this feed.
	FeedSlug string
	// FeedURL is the RSS/Atom URL to poll.
	FeedURL string
	// RetainedItems is the maximum number of events to return from the store.
	RetainedItems int
	// Workers controls how many articles are processed concurrently within a
	// single feed run.  Defaults to defaultWorkers.
	Workers int
	// DisableDedup skips the second LLM dedup call for feeds where each article
	// is inherently unique (e.g. blogs, lifestyle feeds). Defaults to false
	// (dedup enabled).
	DisableDedup bool
	// SkipContentFetch skips fetching the full article text from the link and
	// uses the RSS title + description instead. Set this for feeds (e.g.
	// Medium, Substack) where the RSS already contains the full content or
	// where the link returns 403. Defaults to false (content fetch enabled).
	SkipContentFetch bool
}

// Processor orchestrates the processing pipeline for a single feed.
type Processor struct {
	cfg           Config
	feedFetcher   *fetch.FeedFetcher
	articleFetch  *fetch.ArticleFetcher
	llmClient     *llm.Client
	store         store.Store
	logger        *slog.Logger
}

// New creates a Processor for the given feed configuration.
func New(
	cfg Config,
	feedFetcher *fetch.FeedFetcher,
	articleFetcher *fetch.ArticleFetcher,
	llmClient *llm.Client,
	st store.Store,
) *Processor {
	if cfg.Workers <= 0 {
		cfg.Workers = defaultWorkers
	}
	return &Processor{
		cfg:          cfg,
		feedFetcher:  feedFetcher,
		articleFetch: articleFetcher,
		llmClient:    llmClient,
		store:        st,
		logger:       slog.Default().With("feed", cfg.FeedSlug),
	}
}

// Run executes one full processing cycle for the feed:
//  1. Reset any previously-errored articles back to pending so they are retried.
//  2. Fetch feed items.
//  3. Filter out already-seen GUIDs and insert new ones as pending articles.
//  4. Process each pending article concurrently (extract text → classify →
//     dedup → store).
func (p *Processor) Run(ctx context.Context) error {
	p.logger.Info("starting feed run")

	// Step 1: Reset error articles for retry.
	resetCount, err := p.store.ResetErrorArticles(ctx, p.cfg.FeedSlug)
	if err != nil {
		// Non-fatal: log and continue. We don't want a retry reset failure
		// to block the rest of the run.
		p.logger.Warn("failed to reset error articles", "error", err)
	} else if resetCount > 0 {
		p.logger.Info("error articles reset for retry", "count", resetCount)
	}

	// Step 2: Fetch feed items.
	items, err := p.feedFetcher.Fetch(ctx, p.cfg.FeedURL)
	if err != nil {
		return fmt.Errorf("fetching feed %s: %w", p.cfg.FeedSlug, err)
	}
	p.logger.Info("feed fetched", "items", len(items))

	// Step 3: Filter new items and insert them as pending articles.
	newArticles, err := p.insertNewArticles(ctx, items)
	if err != nil {
		return fmt.Errorf("inserting new articles for %s: %w", p.cfg.FeedSlug, err)
	}
	p.logger.Info("new articles queued", "count", len(newArticles))

	// Also pick up any articles already pending in the store (e.g. error
	// articles that were just reset, or articles left pending from a previous
	// interrupted run). Merge them, deduplicating by ID.
	pendingFromStore, err := p.store.PendingArticles(ctx, p.cfg.FeedSlug)
	if err != nil {
		p.logger.Warn("failed to fetch pending articles from store", "error", err)
	} else {
		seen := make(map[int64]struct{}, len(newArticles))
		for _, a := range newArticles {
			seen[a.ID] = struct{}{}
		}
		for _, a := range pendingFromStore {
			if _, ok := seen[a.ID]; !ok {
				newArticles = append(newArticles, a)
			}
		}
	}
	p.logger.Info("total articles to process", "count", len(newArticles))

	if len(newArticles) == 0 {
		return nil
	}

	// Step 4: Process articles concurrently.
	p.processArticles(ctx, newArticles)

	p.logger.Info("feed run complete")
	return nil
}

// insertNewArticles filters feed items against the store, inserting only
// unseen ones as pending articles.  It returns the IDs and links of the newly
// inserted articles.
func (p *Processor) insertNewArticles(ctx context.Context, items []fetch.FeedItem) ([]store.Article, error) {
	var newArticles []store.Article

	for _, item := range items {
		exists, err := p.store.ArticleExists(ctx, p.cfg.FeedSlug, item.GUID)
		if err != nil {
			return nil, fmt.Errorf("checking article existence for GUID %s: %w", item.GUID, err)
		}
		if exists {
			continue
		}

		a := &store.Article{
			FeedSlug:       p.cfg.FeedSlug,
			GUID:           item.GUID,
			OriginalTitle:  item.Title,
			OriginalLink:   item.Link,
			RSSDescription: item.Description,
			PublishedAt:    item.PublishedAt,
			Status:         "pending",
		}
		id, err := p.store.InsertArticle(ctx, a)
		if err != nil {
			// Log and skip rather than aborting the whole batch.
			p.logger.Warn("failed to insert article", "guid", item.GUID, "error", err)
			continue
		}
		a.ID = id
		newArticles = append(newArticles, *a)
	}

	return newArticles, nil
}

// processArticles fans out article processing across p.cfg.Workers goroutines.
// Errors are logged but do not abort other articles.
func (p *Processor) processArticles(ctx context.Context, articles []store.Article) {
	sem := make(chan struct{}, p.cfg.Workers)
	var wg sync.WaitGroup

	for _, a := range articles {
		a := a // capture loop variable
		wg.Add(1)

		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Done()
			break
		}

		go func() {
			defer wg.Done()
			defer func() { <-sem }()

			if err := p.processArticle(ctx, a); err != nil {
				p.logger.Warn("article processing failed",
					"guid", a.GUID,
					"link", a.OriginalLink,
					"error", err,
				)
			}
		}()
	}

	wg.Wait()
}

// processArticle executes the full pipeline for a single article:
//  1. Fetch full article text.
//  2. Call LLM classify.
//  3. Upsert tags.
//  4. Look up event by key (always — even when dedup is disabled, to prevent
//     race-condition UNIQUE constraint violations from concurrent inserts).
//  5a. New event → insert event, link tags.
//  5b. Existing event + dedup enabled → call LLM dedup → conditionally update.
//  5c. Existing event + dedup disabled → link article without LLM call.
func (p *Processor) processArticle(ctx context.Context, a store.Article) error {
	log := p.logger.With("guid", a.GUID, "article_id", a.ID)
	log.Debug("processing article", "link", a.OriginalLink)

	// --- 1. Fetch full article text ---
	var articleText string
	if p.cfg.SkipContentFetch {
		// Use RSS content directly — no HTTP fetch.
		if a.RSSDescription == "" {
			errMsg := "fetch_content disabled but RSS description is empty"
			_ = p.store.UpdateArticleStatus(ctx, a.ID, "error", &errMsg, nil, false)
			return fmt.Errorf("%s: guid=%s", errMsg, a.GUID)
		}
		articleText = a.OriginalTitle + "\n\n" + a.RSSDescription
		log.Debug("using RSS content (content fetch disabled)", "link", a.OriginalLink)
	} else {
		content, err := p.articleFetch.Fetch(ctx, a.OriginalLink)
		if err != nil {
			if a.RSSDescription == "" {
				// No fallback available: mark as error and skip.
				errMsg := err.Error()
				_ = p.store.UpdateArticleStatus(ctx, a.ID, "error", &errMsg, nil, false)
				return fmt.Errorf("fetching article content (no RSS fallback): %w", err)
			}
			// Fall back to RSS title + description snippet.
			log.Warn("full-text fetch failed, falling back to RSS content",
				"link", a.OriginalLink,
				"error", err,
			)
			articleText = a.OriginalTitle + "\n\n" + a.RSSDescription
		} else {
			articleText = content.Text
			if err := p.store.UpdateArticleFullText(ctx, a.ID, content.Text); err != nil {
				// Non-fatal: we still have the text in memory.
				log.Warn("failed to persist article full text", "error", err)
			}
		}
	}

	// --- 2. Classify with LLM ---
	recentKeys, err := p.store.RecentEventKeys(ctx, p.cfg.FeedSlug, recentEventKeyLimit)
	if err != nil {
		return fmt.Errorf("fetching recent event keys: %w", err)
	}

	allTags, err := p.store.AllTags(ctx)
	if err != nil {
		return fmt.Errorf("fetching existing tags: %w", err)
	}
	tagNames := make([]string, len(allTags))
	for i, t := range allTags {
		tagNames[i] = t.Name
	}

	classifyResp, err := p.llmClient.Classify(ctx, articleText, recentKeys, tagNames)
	if err != nil {
		errMsg := err.Error()
		_ = p.store.UpdateArticleStatus(ctx, a.ID, "error", &errMsg, nil, false)
		return fmt.Errorf("LLM classify: %w", err)
	}

	// Reject classify responses with a degenerate event key — the LLM returns
	// "none" when it cannot identify a discrete real-world event (e.g. listicles,
	// opinion columns, horoscopes).  These cannot be safely deduplicated and
	// should not appear in the output feed.
	if classifyResp.EventKey == "" || classifyResp.EventKey == "none" {
		log.Info("skipping article with no identifiable event",
			"event_key", classifyResp.EventKey,
			"title", a.OriginalTitle,
		)
		_ = p.store.UpdateArticleStatus(ctx, a.ID, "skipped", nil, nil, false)
		return nil
	}

	log.Debug("classified",
		"event_key", classifyResp.EventKey,
		"topics", classifyResp.Topics,
	)

	// --- 3. Upsert tags and collect their IDs ---
	tagIDs, err := p.upsertTags(ctx, classifyResp.Topics)
	if err != nil {
		log.Warn("failed to upsert article tags", "error", err)
		// Non-fatal: continue with empty tag list.
		tagIDs = nil
	} else {
		if err := p.store.LinkArticleTags(ctx, a.ID, tagIDs); err != nil {
			log.Warn("failed to link article tags", "error", err)
		}
	}

	// --- 4. Check for existing event ---
	// Always look up by event key, even when dedup is disabled. This prevents
	// a race condition where two concurrent goroutines generate the same event
	// key and both attempt InsertEvent, causing a UNIQUE constraint violation.
	existing, err := p.store.EventByKey(ctx, p.cfg.FeedSlug, classifyResp.EventKey)
	if err != nil {
		return fmt.Errorf("querying event by key %q: %w", classifyResp.EventKey, err)
	}

	if existing != nil {
		if p.cfg.DisableDedup {
			// Dedup disabled: skip the second LLM call. Just link this article
			// to the existing event without updating the event itself.
			eventID := existing.ID
			if err := p.store.UpdateArticleStatus(ctx, a.ID, "processed", nil, &eventID, false); err != nil {
				log.Warn("failed to update article status", "error", err)
			}
			log.Info("article linked to existing event (dedup disabled)",
				"event_key", existing.EventKey,
				"event_id", existing.ID,
			)
			return nil
		}
		// --- 5b. Existing event: dedup check ---
		return p.handleExistingEvent(ctx, a, articleText, classifyResp, existing, tagIDs, log)
	}

	// --- 5a. New event ---
	return p.handleNewEvent(ctx, a, classifyResp, tagIDs, log)
}

// handleNewEvent creates a new event record and links it to the article.
func (p *Processor) handleNewEvent(
	ctx context.Context,
	a store.Article,
	cr *llm.ClassifyResponse,
	tagIDs []int64,
	log *slog.Logger,
) error {
	now := time.Now().UTC()

	summaryJSON, err := marshalSummary(cr)
	if err != nil {
		return fmt.Errorf("marshalling summary: %w", err)
	}

	ev := &store.Event{
		FeedSlug:    p.cfg.FeedSlug,
		EventKey:    cr.EventKey,
		EventTitle:  cr.EventTitle,
		Summary:     summaryJSON,
		FirstSeen:   now,
		LastUpdated: now,
		LatestLink:  a.OriginalLink,
	}
	eventID, err := p.store.InsertEvent(ctx, ev)
	if err != nil {
		errMsg := err.Error()
		_ = p.store.UpdateArticleStatus(ctx, a.ID, "error", &errMsg, nil, false)
		return fmt.Errorf("inserting event: %w", err)
	}

	// Link event tags.
	if err := p.store.LinkEventTags(ctx, eventID, tagIDs); err != nil {
		log.Warn("failed to link event tags", "event_id", eventID, "error", err)
	}

	// Mark article as processed with new info.
	if err := p.store.UpdateArticleStatus(ctx, a.ID, "processed", nil, &eventID, true); err != nil {
		log.Warn("failed to update article status", "error", err)
	}

	log.Info("new event created",
		"event_key", cr.EventKey,
		"event_id", eventID,
	)
	return nil
}

// handleExistingEvent runs the dedup LLM call and either updates the event or
// marks the article as no new info.
func (p *Processor) handleExistingEvent(
	ctx context.Context,
	a store.Article,
	articleText string,
	cr *llm.ClassifyResponse,
	existing *store.Event,
	tagIDs []int64,
	log *slog.Logger,
) error {
	dedupResp, err := p.llmClient.Dedup(ctx, existing.Summary, articleText)
	if err != nil {
		errMsg := err.Error()
		_ = p.store.UpdateArticleStatus(ctx, a.ID, "error", &errMsg, nil, false)
		return fmt.Errorf("LLM dedup: %w", err)
	}

	log.Debug("dedup result",
		"event_key", existing.EventKey,
		"has_new_info", dedupResp.HasNewInfo,
		"reason", dedupResp.Reason,
	)

	if !dedupResp.HasNewInfo {
		// No new information: store article as skipped.
		if err := p.store.UpdateArticleStatus(ctx, a.ID, "processed", nil, &existing.ID, false); err != nil {
			log.Warn("failed to update article status", "error", err)
		}
		log.Info("duplicate article skipped",
			"event_key", existing.EventKey,
			"reason", dedupResp.Reason,
		)
		return nil
	}

	// New info: update the event summary.
	updatedSummary, err := marshalUpdatedSummary(cr, dedupResp)
	if err != nil {
		return fmt.Errorf("marshalling updated summary: %w", err)
	}

	now := time.Now().UTC()
	if err := p.store.UpdateEventSummary(
		ctx,
		existing.ID,
		updatedSummary,
		a.OriginalLink,
		cr.EventTitle,
		now,
	); err != nil {
		errMsg := err.Error()
		_ = p.store.UpdateArticleStatus(ctx, a.ID, "error", &errMsg, nil, false)
		return fmt.Errorf("updating event summary: %w", err)
	}

	// Merge new tags into the event.
	if err := p.store.LinkEventTags(ctx, existing.ID, tagIDs); err != nil {
		log.Warn("failed to merge event tags", "event_id", existing.ID, "error", err)
	}

	// Mark article as processed with new info.
	if err := p.store.UpdateArticleStatus(ctx, a.ID, "processed", nil, &existing.ID, true); err != nil {
		log.Warn("failed to update article status", "error", err)
	}

	log.Info("event updated with new info",
		"event_key", existing.EventKey,
		"event_id", existing.ID,
		"new_facts", len(dedupResp.NewFacts),
	)
	return nil
}

// upsertTags persists each topic tag and returns their IDs.
// Each tag is normalised against the current tag list before insertion to
// avoid near-duplicate variants (e.g. "gloriavale-christian-community" when
// "gloriavale" already exists).
func (p *Processor) upsertTags(ctx context.Context, topics []string) ([]int64, error) {
	existing, err := p.store.AllTags(ctx)
	if err != nil {
		return nil, fmt.Errorf("fetching tags for normalisation: %w", err)
	}
	existingNames := make([]string, len(existing))
	for i, t := range existing {
		existingNames[i] = t.Name
	}

	ids := make([]int64, 0, len(topics))
	for _, topic := range topics {
		normalised := normaliseTag(topic, existingNames)
		id, err := p.store.UpsertTag(ctx, normalised)
		if err != nil {
			return nil, fmt.Errorf("upserting tag %q: %w", normalised, err)
		}
		ids = append(ids, id)
		// Keep existingNames up to date within this batch so subsequent tags
		// in the same article benefit from tags just committed.
		found := false
		for _, n := range existingNames {
			if n == normalised {
				found = true
				break
			}
		}
		if !found {
			existingNames = append(existingNames, normalised)
		}
	}
	return ids, nil
}

// normaliseTag returns the best matching existing tag for candidate, or
// candidate itself if no sufficiently close match exists.
//
// Matching is done by splitting both slugs on "-" and computing token overlap.
// If the shorter slug's tokens are all contained in the longer slug's tokens
// (i.e. the longer is a multi-word expansion of the shorter), the shorter
// existing tag wins. This catches cases like:
//
//	candidate "gloriavale-christian-community", existing "gloriavale" → "gloriavale"
//	candidate "wellington-city-council",        existing "wellington"  → no match (only 1/3 tokens)
//	candidate "ipca",                           existing "iran"        → no match (different tokens)
func normaliseTag(candidate string, existing []string) string {
	candidateTokens := strings.Split(candidate, "-")
	candidateSet := tokenSet(candidateTokens)

	bestMatch := candidate
	bestLen := len(candidateTokens)

	for _, ex := range existing {
		exTokens := strings.Split(ex, "-")
		exSet := tokenSet(exTokens)

		shorter, longer := exSet, candidateSet
		shorterLen, longerLen := len(exTokens), len(candidateTokens)
		if len(exTokens) > len(candidateTokens) {
			shorter, longer = candidateSet, exSet
			shorterLen, longerLen = len(candidateTokens), len(exTokens)
		}

		// Only collapse if the shorter is strictly shorter (not equal length,
		// which would just be a synonym we can't resolve), has at least 2 tokens
		// (single-token tags like "wellington" are too generic to swallow specific
		// entity slugs like "wellington-city-council"), and all of the shorter's
		// tokens appear in the longer.
		if longerLen <= shorterLen {
			continue
		}
		if shorterLen < 2 {
			continue
		}
		if !allContained(shorter, longer) {
			continue
		}
		// Prefer the shortest existing match.
		if shorterLen < bestLen {
			// The shorter of the two is the existing tag only when exTokens is
			// the shorter side.
			if len(exTokens) < len(candidateTokens) {
				bestMatch = ex
				bestLen = len(exTokens)
			}
			// If candidate is the shorter side it means the existing tag is
			// more specific than us — leave candidate as-is.
		}
	}

	return bestMatch
}

// tokenSet converts a slice of tokens into a set (map) for O(1) lookup.
func tokenSet(tokens []string) map[string]struct{} {
	s := make(map[string]struct{}, len(tokens))
	for _, t := range tokens {
		s[t] = struct{}{}
	}
	return s
}

// allContained returns true if every key in subset exists in superset.
func allContained(subset, superset map[string]struct{}) bool {
	for k := range subset {
		if _, ok := superset[k]; !ok {
			return false
		}
	}
	return true
}

// marshalSummary converts a ClassifyResponse into the JSON stored in
// events.summary for a newly created event.
func marshalSummary(cr *llm.ClassifyResponse) (string, error) {
	s := ArticleSummary{
		Headline:     cr.Headline,
		Summary:      cr.Summary,
		KeyFacts:     cr.KeyFacts,
		Implications: cr.Implications,
	}
	b, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// marshalUpdatedSummary builds the updated JSON summary from a dedup response,
// falling back to the classify response headline/implications if the dedup
// response does not provide an updated summary.
func marshalUpdatedSummary(cr *llm.ClassifyResponse, dr *llm.DedupResponse) (string, error) {
	summary := dr.UpdatedSummary
	if summary == "" {
		summary = cr.Summary
	}

	// Merge implications: prefer dedup's new_implications if available,
	// otherwise keep the classify implications.
	implications := cr.Implications
	if len(dr.NewImplications) > 0 {
		implications = dr.NewImplications
	}

	// Merge key facts: prefer dedup's new_facts if available.
	keyFacts := cr.KeyFacts
	if len(dr.NewFacts) > 0 {
		keyFacts = dr.NewFacts
	}

	s := ArticleSummary{
		Headline:     cr.Headline,
		Summary:      summary,
		KeyFacts:     keyFacts,
		Implications: implications,
	}
	b, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
