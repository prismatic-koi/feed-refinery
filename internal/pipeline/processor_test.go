package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	anthropic "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/prismatic-koi/feed-refinery/internal/fetch"
	"github.com/prismatic-koi/feed-refinery/internal/llm"
	"github.com/prismatic-koi/feed-refinery/internal/store"
)

// newSilentLogger returns a no-op slog.Logger that discards all output.
func newSilentLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// ---------------------------------------------------------------------------
// Test infrastructure helpers
// ---------------------------------------------------------------------------

// minimalAtomFeed returns an Atom feed XML string containing the given items.
// Each item is a pair of (guid, link).
func minimalAtomFeed(items []struct{ guid, link, title string }) string {
	var entries strings.Builder
	for _, it := range items {
		entries.WriteString(fmt.Sprintf(`
  <entry>
    <id>%s</id>
    <title>%s</title>
    <link href="%s"/>
    <updated>2026-01-01T00:00:00Z</updated>
  </entry>`, it.guid, it.title, it.link))
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <title>Test Feed</title>
  <id>urn:test-feed</id>
  <updated>2026-01-01T00:00:00Z</updated>
  %s
</feed>`, entries.String())
}

// minimalHTML returns a minimal HTML page whose body contains the given text,
// large enough for trafilatura to extract something useful.
func minimalHTML(bodyText string) string {
	return fmt.Sprintf(`<!DOCTYPE html>
<html>
<head><title>Article Title</title></head>
<body>
<article>
<h1>Article Title</h1>
<p>%s</p>
<p>This is the full article text about an important topic. It contains detailed
information that makes up the main body of the news piece. The article discusses
various aspects of the story and provides context for readers who want to
understand the full picture of what has happened.</p>
</article>
</body>
</html>`, bodyText)
}

// anthropicSuccessResponse builds a minimal valid Anthropic messages API
// response body containing a single text block with the given content.
func anthropicSuccessResponse(text string) string {
	resp := map[string]any{
		"id":    "msg_test",
		"type":  "message",
		"role":  "assistant",
		"model": "claude-test",
		"content": []map[string]any{
			{"type": "text", "text": text},
		},
		"stop_reason":   "end_turn",
		"stop_sequence": nil,
		"usage": map[string]any{
			"input_tokens":  10,
			"output_tokens": 20,
		},
	}
	b, _ := json.Marshal(resp)
	return string(b)
}

// classifyRespJSON serialises a ClassifyResponse to JSON.
func classifyRespJSON(key, title string) string {
	cr := llm.ClassifyResponse{
		EventKey:     key,
		EventTitle:   title,
		Headline:     title + " headline",
		Summary:      "Summary of " + title,
		KeyFacts:     []string{"fact one", "fact two"},
		Implications: []string{"implication one"},
		Topics:       []string{"technology", "finance"},
	}
	b, _ := json.Marshal(cr)
	return string(b)
}

// dedupRespJSON serialises a DedupResponse to JSON.
func dedupRespJSON(hasNewInfo bool) string {
	dr := llm.DedupResponse{
		HasNewInfo:     hasNewInfo,
		Reason:         "test reason",
		UpdatedSummary: "updated summary",
		NewFacts:       []string{"new fact"},
		NewImplications: []string{"new implication"},
	}
	b, _ := json.Marshal(dr)
	return string(b)
}

// newTestLLMClient creates an llm.Client pointed at the given httptest server.
func newTestLLMClient(baseURL string) *llm.Client {
	ac := anthropic.NewClient(
		option.WithAPIKey("test-key"),
		option.WithBaseURL(baseURL),
		option.WithMaxRetries(0),
	)
	return llm.NewClientFromSDK(ac, "claude-test", 256, llm.RetryConfig{
		MaxAttempts:     2,
		InitialInterval: 1 * time.Millisecond,
		MaxInterval:     5 * time.Millisecond,
		Multiplier:      2.0,
	})
}

// openTestStore opens an in-memory SQLite store for testing.
func openTestStore(t *testing.T) store.Store {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("opening test store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// newTestProcessor wires up a Processor using real httptest server URLs.
func newTestProcessor(
	t *testing.T,
	feedServerURL string,
	llmServerURL string,
	st store.Store,
) *Processor {
	t.Helper()
	feedFetcher := fetch.NewFeedFetcher(5 * time.Second)
	articleFetcher := fetch.NewArticleFetcher(5 * time.Second)
	llmClient := newTestLLMClient(llmServerURL)

	cfg := Config{
		FeedSlug:      "test-feed",
		FeedURL:       feedServerURL + "/feed.xml",
		RetainedItems: 10,
		Workers:       2,
	}
	return New(cfg, feedFetcher, articleFetcher, llmClient, st)
}

// ---------------------------------------------------------------------------
// insertNewArticles
// ---------------------------------------------------------------------------

func TestInsertNewArticles_AllNew(t *testing.T) {
	// Three items, none previously seen.
	articleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Not called in this test — just providing a valid URL for the feed items.
		w.WriteHeader(http.StatusOK)
	}))
	defer articleSrv.Close()

	items := []fetch.FeedItem{
		{GUID: "guid-1", Title: "Article 1", Link: articleSrv.URL + "/a1"},
		{GUID: "guid-2", Title: "Article 2", Link: articleSrv.URL + "/a2"},
		{GUID: "guid-3", Title: "Article 3", Link: articleSrv.URL + "/a3"},
	}

	st := openTestStore(t)
	p := &Processor{
		cfg:   Config{FeedSlug: "test-feed"},
		store: st,
	}
	p.logger = newSilentLogger()

	got, err := p.insertNewArticles(context.Background(), items)
	if err != nil {
		t.Fatalf("insertNewArticles: %v", err)
	}
	if len(got) != 3 {
		t.Errorf("got %d new articles, want 3", len(got))
	}
	for _, a := range got {
		if a.ID == 0 {
			t.Errorf("article %q has ID 0", a.GUID)
		}
		if a.Status != "pending" {
			t.Errorf("article %q status = %q, want pending", a.GUID, a.Status)
		}
	}
}

func TestInsertNewArticles_SkipAlreadySeen(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	// Pre-insert one article.
	existing := &store.Article{
		FeedSlug: "test-feed",
		GUID:     "guid-existing",
		Status:   "processed",
	}
	if _, err := st.InsertArticle(ctx, existing); err != nil {
		t.Fatalf("pre-inserting article: %v", err)
	}

	items := []fetch.FeedItem{
		{GUID: "guid-existing", Title: "Old", Link: "http://example.com/old"},
		{GUID: "guid-new", Title: "New", Link: "http://example.com/new"},
	}

	p := &Processor{
		cfg:   Config{FeedSlug: "test-feed"},
		store: st,
	}
	p.logger = newSilentLogger()

	got, err := p.insertNewArticles(ctx, items)
	if err != nil {
		t.Fatalf("insertNewArticles: %v", err)
	}
	if len(got) != 1 {
		t.Errorf("got %d articles, want 1", len(got))
	}
	if got[0].GUID != "guid-new" {
		t.Errorf("got GUID %q, want guid-new", got[0].GUID)
	}
}

func TestInsertNewArticles_EmptyFeed(t *testing.T) {
	st := openTestStore(t)
	p := &Processor{
		cfg:   Config{FeedSlug: "test-feed"},
		store: st,
	}
	p.logger = newSilentLogger()

	got, err := p.insertNewArticles(context.Background(), nil)
	if err != nil {
		t.Fatalf("insertNewArticles: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("got %d articles, want 0", len(got))
	}
}

// ---------------------------------------------------------------------------
// processArticle — new event path
// ---------------------------------------------------------------------------

func TestProcessArticle_NewEvent(t *testing.T) {
	// Serve a real article HTML page.
	articleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, minimalHTML("Breaking news about an important story."))
	}))
	defer articleSrv.Close()

	// Serve classify response (no dedup needed for new event).
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, anthropicSuccessResponse(classifyRespJSON("new-event-2026", "New Story")))
	}))
	defer llmSrv.Close()

	st := openTestStore(t)
	ctx := context.Background()

	// Insert a pending article pointing to our test article server.
	a := &store.Article{
		FeedSlug:      "test-feed",
		GUID:          "guid-new-event",
		OriginalTitle: "New Story",
		OriginalLink:  articleSrv.URL + "/article",
		Status:        "pending",
	}
	id, err := st.InsertArticle(ctx, a)
	if err != nil {
		t.Fatalf("inserting article: %v", err)
	}
	a.ID = id

	p := &Processor{
		cfg:          Config{FeedSlug: "test-feed", Workers: 1},
		articleFetch: fetch.NewArticleFetcher(5 * time.Second),
		llmClient:    newTestLLMClient(llmSrv.URL),
		store:        st,
	}
	p.logger = newSilentLogger()

	if err := p.processArticle(ctx, *a); err != nil {
		t.Fatalf("processArticle: %v", err)
	}

	// Verify the event was created.
	ev, err := st.EventByKey(ctx, "test-feed", "new-event-2026")
	if err != nil {
		t.Fatalf("EventByKey: %v", err)
	}
	if ev == nil {
		t.Fatal("expected event to be created, got nil")
	}
	if ev.EventKey != "new-event-2026" {
		t.Errorf("EventKey = %q, want new-event-2026", ev.EventKey)
	}
	if ev.LatestLink != articleSrv.URL+"/article" {
		t.Errorf("LatestLink = %q, want article URL", ev.LatestLink)
	}

	// Verify the summary JSON is valid ArticleSummary.
	var summary ArticleSummary
	if err := json.Unmarshal([]byte(ev.Summary), &summary); err != nil {
		t.Fatalf("parsing event summary: %v", err)
	}
	if summary.Summary == "" {
		t.Error("expected non-empty summary")
	}
}

// ---------------------------------------------------------------------------
// processArticle — existing event, has new info
// ---------------------------------------------------------------------------

func TestProcessArticle_ExistingEvent_HasNewInfo(t *testing.T) {
	articleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, minimalHTML("Follow-up article with new information."))
	}))
	defer articleSrv.Close()

	// LLM serves classify first, then dedup.
	var callCount atomic.Int32
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		n := callCount.Add(1)
		if n == 1 {
			// First call: classify.
			fmt.Fprint(w, anthropicSuccessResponse(classifyRespJSON("existing-event-2026", "Existing Story")))
		} else {
			// Second call: dedup — has new info.
			fmt.Fprint(w, anthropicSuccessResponse(dedupRespJSON(true)))
		}
	}))
	defer llmSrv.Close()

	st := openTestStore(t)
	ctx := context.Background()

	// Pre-create the event so processArticle hits the existing-event branch.
	now := time.Now().UTC()
	existingEv := &store.Event{
		FeedSlug:    "test-feed",
		EventKey:    "existing-event-2026",
		EventTitle:  "Existing Story",
		Summary:     `{"headline":"Old","summary":"Old summary","key_facts":[],"implications":[]}`,
		FirstSeen:   now,
		LastUpdated: now,
		LatestLink:  "http://example.com/original",
	}
	evID, err := st.InsertEvent(ctx, existingEv)
	if err != nil {
		t.Fatalf("inserting event: %v", err)
	}

	// Insert a pending article.
	a := &store.Article{
		FeedSlug:      "test-feed",
		GUID:          "guid-follow-up",
		OriginalTitle: "Follow Up",
		OriginalLink:  articleSrv.URL + "/follow-up",
		Status:        "pending",
	}
	aID, err := st.InsertArticle(ctx, a)
	if err != nil {
		t.Fatalf("inserting article: %v", err)
	}
	a.ID = aID

	p := &Processor{
		cfg:          Config{FeedSlug: "test-feed", Workers: 1},
		articleFetch: fetch.NewArticleFetcher(5 * time.Second),
		llmClient:    newTestLLMClient(llmSrv.URL),
		store:        st,
	}
	p.logger = newSilentLogger()

	if err := p.processArticle(ctx, *a); err != nil {
		t.Fatalf("processArticle: %v", err)
	}

	// The event should be updated (latest_link should now point to the new article).
	ev, err := st.EventByKey(ctx, "test-feed", "existing-event-2026")
	if err != nil {
		t.Fatalf("EventByKey: %v", err)
	}
	if ev.LatestLink != articleSrv.URL+"/follow-up" {
		t.Errorf("LatestLink = %q, want follow-up URL", ev.LatestLink)
	}
	if ev.ID != evID {
		t.Errorf("event ID changed unexpectedly")
	}

	// Two LLM calls should have been made (classify + dedup).
	if callCount.Load() != 2 {
		t.Errorf("expected 2 LLM calls, got %d", callCount.Load())
	}
}

// ---------------------------------------------------------------------------
// processArticle — existing event, no new info (dedup skips update)
// ---------------------------------------------------------------------------

func TestProcessArticle_ExistingEvent_NoNewInfo(t *testing.T) {
	articleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, minimalHTML("Duplicate article with no new information."))
	}))
	defer articleSrv.Close()

	originalLink := "http://example.com/original"

	var callCount atomic.Int32
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		n := callCount.Add(1)
		if n == 1 {
			fmt.Fprint(w, anthropicSuccessResponse(classifyRespJSON("existing-event-2026", "Existing Story")))
		} else {
			// Dedup says no new info.
			fmt.Fprint(w, anthropicSuccessResponse(dedupRespJSON(false)))
		}
	}))
	defer llmSrv.Close()

	st := openTestStore(t)
	ctx := context.Background()

	now := time.Now().UTC()
	existingEv := &store.Event{
		FeedSlug:    "test-feed",
		EventKey:    "existing-event-2026",
		EventTitle:  "Existing Story",
		Summary:     `{"headline":"Old","summary":"Old summary","key_facts":[],"implications":[]}`,
		FirstSeen:   now,
		LastUpdated: now,
		LatestLink:  originalLink,
	}
	if _, err := st.InsertEvent(ctx, existingEv); err != nil {
		t.Fatalf("inserting event: %v", err)
	}

	a := &store.Article{
		FeedSlug:      "test-feed",
		GUID:          "guid-duplicate",
		OriginalTitle: "Duplicate",
		OriginalLink:  articleSrv.URL + "/dup",
		Status:        "pending",
	}
	aID, err := st.InsertArticle(ctx, a)
	if err != nil {
		t.Fatalf("inserting article: %v", err)
	}
	a.ID = aID

	p := &Processor{
		cfg:          Config{FeedSlug: "test-feed", Workers: 1},
		articleFetch: fetch.NewArticleFetcher(5 * time.Second),
		llmClient:    newTestLLMClient(llmSrv.URL),
		store:        st,
	}
	p.logger = newSilentLogger()

	if err := p.processArticle(ctx, *a); err != nil {
		t.Fatalf("processArticle: %v", err)
	}

	// LatestLink must NOT be updated since there was no new info.
	ev, err := st.EventByKey(ctx, "test-feed", "existing-event-2026")
	if err != nil {
		t.Fatalf("EventByKey: %v", err)
	}
	if ev.LatestLink != originalLink {
		t.Errorf("LatestLink changed to %q, want original %q", ev.LatestLink, originalLink)
	}

	if callCount.Load() != 2 {
		t.Errorf("expected 2 LLM calls, got %d", callCount.Load())
	}
}

// ---------------------------------------------------------------------------
// processArticle — article fetch failure
// ---------------------------------------------------------------------------

func TestProcessArticle_ArticleFetchFailure(t *testing.T) {
	// Server returns 500 for the article.
	articleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer articleSrv.Close()

	// LLM server should never be called.
	llmCalled := false
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalled = true
		w.WriteHeader(http.StatusOK)
	}))
	defer llmSrv.Close()

	st := openTestStore(t)
	ctx := context.Background()

	a := &store.Article{
		FeedSlug:      "test-feed",
		GUID:          "guid-fail",
		OriginalTitle: "Will Fail",
		OriginalLink:  articleSrv.URL + "/500",
		Status:        "pending",
	}
	aID, err := st.InsertArticle(ctx, a)
	if err != nil {
		t.Fatalf("inserting article: %v", err)
	}
	a.ID = aID

	p := &Processor{
		cfg:          Config{FeedSlug: "test-feed", Workers: 1},
		articleFetch: fetch.NewArticleFetcher(5 * time.Second),
		llmClient:    newTestLLMClient(llmSrv.URL),
		store:        st,
	}
	p.logger = newSilentLogger()

	err = p.processArticle(ctx, *a)
	if err == nil {
		t.Fatal("expected error from article fetch failure, got nil")
	}
	if !strings.Contains(err.Error(), "fetching article content") {
		t.Errorf("unexpected error: %v", err)
	}
	if llmCalled {
		t.Error("LLM should not be called when article fetch fails")
	}
}

// ---------------------------------------------------------------------------
// Run — end-to-end integration: new articles queued and processed
// ---------------------------------------------------------------------------

func TestRun_EndToEnd(t *testing.T) {
	// Article server: serve HTML for the single article.
	articleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, minimalHTML("Full article text about breaking news."))
	}))
	defer articleSrv.Close()

	// Feed server: serve an Atom feed with one item pointing at the article server.
	feedItems := []struct{ guid, link, title string }{
		{"guid-e2e", articleSrv.URL + "/article", "End-to-End Article"},
	}
	feedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/atom+xml")
		fmt.Fprint(w, minimalAtomFeed(feedItems))
	}))
	defer feedSrv.Close()

	// LLM server: respond to classify.
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, anthropicSuccessResponse(classifyRespJSON("e2e-event-2026", "E2E Story")))
	}))
	defer llmSrv.Close()

	st := openTestStore(t)

	cfg := Config{
		FeedSlug:      "test-feed",
		FeedURL:       feedSrv.URL + "/feed.xml",
		RetainedItems: 10,
		Workers:       1,
	}
	p := New(
		cfg,
		fetch.NewFeedFetcher(5*time.Second),
		fetch.NewArticleFetcher(5*time.Second),
		newTestLLMClient(llmSrv.URL),
		st,
	)

	if err := p.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	// The event should exist in the store.
	ev, err := st.EventByKey(context.Background(), "test-feed", "e2e-event-2026")
	if err != nil {
		t.Fatalf("EventByKey: %v", err)
	}
	if ev == nil {
		t.Fatal("expected event e2e-event-2026 to exist, got nil")
	}
	if ev.EventTitle != "E2E Story" {
		t.Errorf("EventTitle = %q, want E2E Story", ev.EventTitle)
	}
}

// ---------------------------------------------------------------------------
// Run — second run on same feed skips already-seen articles
// ---------------------------------------------------------------------------

func TestRun_SecondRunSkipsSeenArticles(t *testing.T) {
	articleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, minimalHTML("Article text."))
	}))
	defer articleSrv.Close()

	feedItems := []struct{ guid, link, title string }{
		{"guid-seen", articleSrv.URL + "/article", "Already Seen Article"},
	}
	feedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/atom+xml")
		fmt.Fprint(w, minimalAtomFeed(feedItems))
	}))
	defer feedSrv.Close()

	var llmCallCount atomic.Int32
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCallCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, anthropicSuccessResponse(classifyRespJSON("seen-event-2026", "Seen Story")))
	}))
	defer llmSrv.Close()

	st := openTestStore(t)

	cfg := Config{
		FeedSlug:      "test-feed",
		FeedURL:       feedSrv.URL + "/feed.xml",
		RetainedItems: 10,
		Workers:       1,
	}
	mkProc := func() *Processor {
		return New(
			cfg,
			fetch.NewFeedFetcher(5*time.Second),
			fetch.NewArticleFetcher(5*time.Second),
			newTestLLMClient(llmSrv.URL),
			st,
		)
	}

	// First run: should call LLM once.
	if err := mkProc().Run(context.Background()); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	firstCount := llmCallCount.Load()
	if firstCount == 0 {
		t.Fatal("expected at least one LLM call on first run")
	}

	// Second run: same feed, same article — LLM should NOT be called again.
	if err := mkProc().Run(context.Background()); err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if llmCallCount.Load() != firstCount {
		t.Errorf("LLM was called on second run (total %d calls, first run had %d)",
			llmCallCount.Load(), firstCount)
	}
}

// ---------------------------------------------------------------------------
// Tag management
// ---------------------------------------------------------------------------

func TestProcessArticle_TagsCreatedAndLinked(t *testing.T) {
	articleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, minimalHTML("Article about technology and finance."))
	}))
	defer articleSrv.Close()

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// classifyRespJSON returns Topics: ["technology", "finance"]
		fmt.Fprint(w, anthropicSuccessResponse(classifyRespJSON("tagged-event-2026", "Tagged Story")))
	}))
	defer llmSrv.Close()

	st := openTestStore(t)
	ctx := context.Background()

	a := &store.Article{
		FeedSlug:      "test-feed",
		GUID:          "guid-tagged",
		OriginalTitle: "Tagged Article",
		OriginalLink:  articleSrv.URL + "/tagged",
		Status:        "pending",
	}
	aID, err := st.InsertArticle(ctx, a)
	if err != nil {
		t.Fatalf("inserting article: %v", err)
	}
	a.ID = aID

	p := &Processor{
		cfg:          Config{FeedSlug: "test-feed", Workers: 1},
		articleFetch: fetch.NewArticleFetcher(5 * time.Second),
		llmClient:    newTestLLMClient(llmSrv.URL),
		store:        st,
	}
	p.logger = newSilentLogger()

	if err := p.processArticle(ctx, *a); err != nil {
		t.Fatalf("processArticle: %v", err)
	}

	// Verify tags exist in the store.
	tags, err := st.AllTags(ctx)
	if err != nil {
		t.Fatalf("AllTags: %v", err)
	}
	if len(tags) < 2 {
		t.Errorf("expected at least 2 tags, got %d", len(tags))
	}

	// Verify the event has the tags linked.
	ev, err := st.EventByKey(ctx, "test-feed", "tagged-event-2026")
	if err != nil || ev == nil {
		t.Fatalf("EventByKey: ev=%v err=%v", ev, err)
	}
	evTags, err := st.TagsForEvent(ctx, ev.ID)
	if err != nil {
		t.Fatalf("TagsForEvent: %v", err)
	}
	if len(evTags) < 2 {
		t.Errorf("expected at least 2 event tags, got %d", len(evTags))
	}
}

// ---------------------------------------------------------------------------
// Concurrency: processArticles respects Workers limit
// ---------------------------------------------------------------------------

func TestProcessArticles_ConcurrencyRespected(t *testing.T) {
	const numArticles = 6
	const maxWorkers = 2

	var (
		concurrent    atomic.Int32
		maxConcurrent atomic.Int32
		articleHits   atomic.Int32
	)

	articleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Track concurrent goroutines hitting the article server.
		cur := concurrent.Add(1)
		defer concurrent.Add(-1)
		articleHits.Add(1)

		// Update max if needed (lock-free CAS loop).
		for {
			old := maxConcurrent.Load()
			if cur <= old {
				break
			}
			if maxConcurrent.CompareAndSwap(old, cur) {
				break
			}
		}

		// Slight delay so goroutines overlap and we can observe concurrency.
		time.Sleep(15 * time.Millisecond)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, minimalHTML("Article content."))
	}))
	defer articleSrv.Close()

	var llmCallCount atomic.Int32
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := llmCallCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, anthropicSuccessResponse(
			classifyRespJSON(fmt.Sprintf("event-%d", n), fmt.Sprintf("Event %d", n)),
		))
	}))
	defer llmSrv.Close()

	st := openTestStore(t)
	ctx := context.Background()

	var articles []store.Article
	for i := 0; i < numArticles; i++ {
		a := &store.Article{
			FeedSlug:      "test-feed",
			GUID:          fmt.Sprintf("guid-%d", i),
			OriginalTitle: fmt.Sprintf("Article %d", i),
			OriginalLink:  fmt.Sprintf("%s/article-%d", articleSrv.URL, i),
			Status:        "pending",
		}
		id, err := st.InsertArticle(ctx, a)
		if err != nil {
			t.Fatalf("inserting article %d: %v", i, err)
		}
		a.ID = id
		articles = append(articles, *a)
	}

	p := &Processor{
		cfg:          Config{FeedSlug: "test-feed", Workers: maxWorkers},
		articleFetch: fetch.NewArticleFetcher(5 * time.Second),
		llmClient:    newTestLLMClient(llmSrv.URL),
		store:        st,
	}
	p.logger = newSilentLogger()

	p.processArticles(ctx, articles)

	// All articles must have been fetched.
	if got := articleHits.Load(); got != numArticles {
		t.Errorf("article server hit %d times, want %d", got, numArticles)
	}

	// Concurrency must never exceed the Workers limit.
	if got := maxConcurrent.Load(); got > int32(maxWorkers) {
		t.Errorf("max concurrent article fetches = %d, exceeds workers limit %d", got, maxWorkers)
	}
}

// ---------------------------------------------------------------------------
// normaliseTag
// ---------------------------------------------------------------------------

func TestNormaliseTag(t *testing.T) {
	cases := []struct {
		name      string
		candidate string
		existing  []string
		want      string
	}{
		{
			name:      "exact match returns existing",
			candidate: "gloriavale",
			existing:  []string{"gloriavale", "crime"},
			want:      "gloriavale",
		},
		{
			name:      "expansion collapsed to shorter existing",
			candidate: "gloriavale-christian-community",
			existing:  []string{"gloriavale-christian", "crime"},
			want:      "gloriavale-christian",
		},
		{
			name:      "no match returns candidate unchanged",
			candidate: "hmnzs-manawanui",
			existing:  []string{"gloriavale", "crime"},
			want:      "hmnzs-manawanui",
		},
		{
			name:      "single token vs unrelated single token — no collapse",
			candidate: "iran",
			existing:  []string{"ipca"},
			want:      "iran",
		},
		{
			name:      "partial overlap not enough — do not collapse",
			candidate: "wellington-city-council",
			existing:  []string{"wellington"},
			want:      "wellington-city-council",
		},
		{
			name:      "existing is more specific than candidate — keep candidate",
			candidate: "wellington",
			existing:  []string{"wellington-city-council"},
			want:      "wellington",
		},
		{
			name:      "multi-token exact subset — collapse",
			candidate: "new-zealand-police-force",
			existing:  []string{"new-zealand-police"},
			want:      "new-zealand-police",
		},
		{
			name:      "no existing tags — return candidate",
			candidate: "some-new-tag",
			existing:  []string{},
			want:      "some-new-tag",
		},
		{
			name:      "prefer shortest existing match",
			candidate: "gloriavale-christian-community-nz",
			existing:  []string{"gloriavale", "gloriavale-christian"},
			want:      "gloriavale-christian",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := normaliseTag(tc.candidate, tc.existing)
			if got != tc.want {
				t.Errorf("normaliseTag(%q, %v) = %q, want %q", tc.candidate, tc.existing, got, tc.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// DisableDedup — collision avoidance
// ---------------------------------------------------------------------------

// TestProcessArticle_DisableDedup_DuplicateKeyNoError verifies that when two
// articles share the same LLM-generated event key and dedup is disabled, the
// second article is linked to the existing event rather than causing a UNIQUE
// constraint error.
func TestProcessArticle_DisableDedup_DuplicateKeyNoError(t *testing.T) {
	articleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, minimalHTML("Article about the same event."))
	}))
	defer articleSrv.Close()

	// Both classify calls return the same event key.
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, anthropicSuccessResponse(classifyRespJSON("shared-event-key-2026", "Shared Event")))
	}))
	defer llmSrv.Close()

	st := openTestStore(t)
	ctx := context.Background()

	p := &Processor{
		cfg:          Config{FeedSlug: "test-feed", Workers: 1, DisableDedup: true},
		articleFetch: fetch.NewArticleFetcher(5 * time.Second),
		llmClient:    newTestLLMClient(llmSrv.URL),
		store:        st,
	}
	p.logger = newSilentLogger()

	// First article: creates the event.
	a1 := &store.Article{
		FeedSlug:      "test-feed",
		GUID:          "guid-first",
		OriginalTitle: "First Article",
		OriginalLink:  articleSrv.URL + "/first",
		Status:        "pending",
	}
	id1, err := st.InsertArticle(ctx, a1)
	if err != nil {
		t.Fatalf("inserting first article: %v", err)
	}
	a1.ID = id1

	if err := p.processArticle(ctx, *a1); err != nil {
		t.Fatalf("processArticle (first): %v", err)
	}

	// Second article: same event key — must not error.
	a2 := &store.Article{
		FeedSlug:      "test-feed",
		GUID:          "guid-second",
		OriginalTitle: "Second Article",
		OriginalLink:  articleSrv.URL + "/second",
		Status:        "pending",
	}
	id2, err := st.InsertArticle(ctx, a2)
	if err != nil {
		t.Fatalf("inserting second article: %v", err)
	}
	a2.ID = id2

	if err := p.processArticle(ctx, *a2); err != nil {
		t.Fatalf("processArticle (second): unexpected error: %v", err)
	}

	// Both articles should be processed, linked to the same event.
	ev, err := st.EventByKey(ctx, "test-feed", "shared-event-key-2026")
	if err != nil || ev == nil {
		t.Fatalf("EventByKey: ev=%v err=%v", ev, err)
	}

	rows, err := st.PendingArticles(ctx, "test-feed")
	if err != nil {
		t.Fatalf("PendingArticles: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("expected 0 pending articles, got %d", len(rows))
	}
}

// ---------------------------------------------------------------------------
// ResetErrorArticles / retry
// ---------------------------------------------------------------------------

// TestRun_RetryErrorArticles verifies that articles in error status are reset
// to pending at the start of a Run and then successfully reprocessed.
func TestRun_RetryErrorArticles(t *testing.T) {
	articleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, minimalHTML("Retry article content."))
	}))
	defer articleSrv.Close()

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, anthropicSuccessResponse(classifyRespJSON("retry-event-2026", "Retry Story")))
	}))
	defer llmSrv.Close()

	// Feed server returns an empty feed so no new articles are injected.
	feedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/atom+xml")
		fmt.Fprint(w, minimalAtomFeed(nil))
	}))
	defer feedSrv.Close()

	st := openTestStore(t)
	ctx := context.Background()

	// Pre-insert an article in error state.
	errMsg := "previous transient error"
	a := &store.Article{
		FeedSlug:      "test-feed",
		GUID:          "guid-error",
		OriginalTitle: "Error Article",
		OriginalLink:  articleSrv.URL + "/article",
		Status:        "error",
		ErrorMessage:  &errMsg,
	}
	id, err := st.InsertArticle(ctx, a)
	if err != nil {
		t.Fatalf("inserting article: %v", err)
	}
	// Manually set status to error (InsertArticle uses whatever Status is set).
	if err := st.UpdateArticleStatus(ctx, id, "error", &errMsg, nil, false); err != nil {
		t.Fatalf("setting article to error: %v", err)
	}

	p := New(
		Config{FeedSlug: "test-feed", FeedURL: feedSrv.URL, Workers: 1},
		fetch.NewFeedFetcher(5*time.Second),
		fetch.NewArticleFetcher(5*time.Second),
		newTestLLMClient(llmSrv.URL),
		st,
	)
	// Replace logger with silent one.
	p.logger = newSilentLogger()

	if err := p.Run(ctx); err != nil {
		t.Fatalf("Run: %v", err)
	}

	// The error article should now be processed with an event.
	ev, err := st.EventByKey(ctx, "test-feed", "retry-event-2026")
	if err != nil {
		t.Fatalf("EventByKey: %v", err)
	}
	if ev == nil {
		t.Fatal("expected event to be created for retried article, got nil")
	}
}
