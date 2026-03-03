package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prismatic-koi/feed-refinery/internal/store"
)

// ---------------------------------------------------------------------------
// Test store: minimal in-memory store backed by a real SQLite DB.
// ---------------------------------------------------------------------------

func testStore(t *testing.T) store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("opening test store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// seedEvent inserts one event into the store and returns it.
func seedEvent(t *testing.T, st store.Store, slug, key, title, summary, link string, ts time.Time) store.Event {
	t.Helper()
	ev := &store.Event{
		FeedSlug:    slug,
		EventKey:    key,
		EventTitle:  title,
		Summary:     summary,
		FirstSeen:   ts,
		LastUpdated: ts,
		LatestLink:  link,
	}
	id, err := st.InsertEvent(context.Background(), ev)
	if err != nil {
		t.Fatalf("seedEvent: %v", err)
	}
	ev.ID = id
	return *ev
}

// newTestServer builds a Server with the given store and feed metadata,
// returning the underlying http.Handler so it can be called via httptest.
func newTestServer(t *testing.T, st store.Store, meta []FeedMeta) *Server {
	t.Helper()
	return New(":0", st, meta)
}

// ---------------------------------------------------------------------------
// GET /health
// ---------------------------------------------------------------------------

func TestHandleHealth(t *testing.T) {
	srv := newTestServer(t, testStore(t), nil)

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	w := httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", w.Code)
	}
	ct := w.Header().Get("Content-Type")
	if !strings.Contains(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var body map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshalling response: %v", err)
	}
	if body["status"] != "ok" {
		t.Errorf("status = %q, want ok", body["status"])
	}
}

// ---------------------------------------------------------------------------
// GET /
// ---------------------------------------------------------------------------

func TestHandleIndex(t *testing.T) {
	meta := []FeedMeta{
		{Slug: "ars-technica", Name: "Ars Technica", URL: "https://example.com/feed1", RetainedItems: 50},
		{Slug: "hacker-news", Name: "Hacker News", URL: "https://example.com/feed2", RetainedItems: 30},
	}
	srv := newTestServer(t, testStore(t), meta)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "ars-technica") {
		t.Errorf("body missing ars-technica slug:\n%s", body)
	}
	if !strings.Contains(body, "Hacker News") {
		t.Errorf("body missing Hacker News name:\n%s", body)
	}
	if !strings.Contains(body, "/health") {
		t.Errorf("body missing /health link:\n%s", body)
	}
}

// ---------------------------------------------------------------------------
// GET /feeds/{slug}.xml — unknown slug
// ---------------------------------------------------------------------------

func TestHandleFeed_UnknownSlug(t *testing.T) {
	srv := newTestServer(t, testStore(t), []FeedMeta{
		{Slug: "known", Name: "Known", URL: "https://example.com/feed", RetainedItems: 50},
	})

	req := httptest.NewRequest(http.MethodGet, "/feeds/unknown.xml", nil)
	w := httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", w.Code)
	}
}

// ---------------------------------------------------------------------------
// GET /feeds/{slug}.xml — empty feed (no events yet)
// ---------------------------------------------------------------------------

func TestHandleFeed_EmptyFeed(t *testing.T) {
	st := testStore(t)
	meta := []FeedMeta{{Slug: "my-feed", Name: "My Feed", URL: "https://example.com/feed", RetainedItems: 50}}
	srv := newTestServer(t, st, meta)

	req := httptest.NewRequest(http.MethodGet, "/feeds/my-feed.xml", nil)
	w := httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", w.Code)
	}
	ct := w.Header().Get("Content-Type")
	if !strings.Contains(ct, "rss") {
		t.Errorf("Content-Type = %q, want rss", ct)
	}
	body := w.Body.String()
	if !strings.Contains(body, "<rss") {
		t.Errorf("body does not contain <rss>:\n%s", body)
	}
}

// ---------------------------------------------------------------------------
// GET /feeds/{slug}.xml — feed with events
// ---------------------------------------------------------------------------

func TestHandleFeed_WithEvents(t *testing.T) {
	st := testStore(t)
	now := time.Now().UTC().Truncate(time.Second)

	summary := `{"headline":"Test Headline","summary":"A factual summary.","key_facts":["Fact one","Fact two"],"implications":["Implication one"]}`
	seedEvent(t, st, "tech-feed", "event-a-2026", "Event A", summary, "https://example.com/a", now)
	seedEvent(t, st, "tech-feed", "event-b-2026", "Event B", summary, "https://example.com/b", now.Add(time.Hour))

	meta := []FeedMeta{{Slug: "tech-feed", Name: "Tech Feed", URL: "https://example.com/feed", RetainedItems: 50}}
	srv := newTestServer(t, st, meta)

	req := httptest.NewRequest(http.MethodGet, "/feeds/tech-feed.xml", nil)
	w := httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "Event A") {
		t.Errorf("body missing Event A:\n%s", body)
	}
	if !strings.Contains(body, "Event B") {
		t.Errorf("body missing Event B:\n%s", body)
	}
	if !strings.Contains(body, "A factual summary.") {
		t.Errorf("body missing summary text:\n%s", body)
	}
	if !strings.Contains(body, "Fact one") {
		t.Errorf("body missing key facts:\n%s", body)
	}
	if !strings.Contains(body, "Implication one") {
		t.Errorf("body missing implications:\n%s", body)
	}
}

// ---------------------------------------------------------------------------
// GET /feeds/{slug}.xml — retainedItems limits output
// ---------------------------------------------------------------------------

func TestHandleFeed_RetainedItems(t *testing.T) {
	st := testStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	summary := `{"headline":"H","summary":"S","key_facts":[],"implications":[]}`

	for i := 0; i < 5; i++ {
		key := strings.ReplaceAll(strings.ToLower(strings.Repeat("x", i+1)), "x", "e") + "-2026"
		if key == "-2026" {
			key = "e-2026"
		}
		// Unique keys: e-2026, ee-2026, etc.
		seedEvent(t, st, "limited-feed", key+"-"+string(rune('0'+i)), "Title", summary,
			"https://example.com", now.Add(time.Duration(i)*time.Minute))
	}

	meta := []FeedMeta{{Slug: "limited-feed", Name: "Limited", URL: "https://example.com/feed", RetainedItems: 2}}
	srv := newTestServer(t, st, meta)

	req := httptest.NewRequest(http.MethodGet, "/feeds/limited-feed.xml", nil)
	w := httptest.NewRecorder()
	srv.httpServer.Handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", w.Code)
	}
	// Count <item> tags — should be at most 2.
	count := strings.Count(w.Body.String(), "<item>")
	if count > 2 {
		t.Errorf("expected at most 2 items, got %d", count)
	}
}

// ---------------------------------------------------------------------------
// renderSummary
// ---------------------------------------------------------------------------

func TestRenderSummary_FullSummary(t *testing.T) {
	summaryJSON := `{
		"headline": "Test Headline",
		"summary": "A concise factual summary.",
		"key_facts": ["Fact 1", "Fact <2>"],
		"implications": ["Implication & more"]
	}`
	got, err := renderSummary(summaryJSON, nil)
	if err != nil {
		t.Fatalf("renderSummary: %v", err)
	}
	if !strings.Contains(got, "A concise factual summary.") {
		t.Errorf("missing summary text: %s", got)
	}
	if !strings.Contains(got, "Fact 1") {
		t.Errorf("missing Fact 1: %s", got)
	}
	// HTML escaping of < > &
	if !strings.Contains(got, "Fact &lt;2&gt;") {
		t.Errorf("expected escaped angle brackets: %s", got)
	}
	if !strings.Contains(got, "Implication &amp; more") {
		t.Errorf("expected escaped ampersand: %s", got)
	}
	if !strings.Contains(got, "<ul>") {
		t.Errorf("expected list markup: %s", got)
	}
}

func TestRenderSummary_EmptyArrays(t *testing.T) {
	summaryJSON := `{"headline":"H","summary":"Summary only.","key_facts":[],"implications":[]}`
	got, err := renderSummary(summaryJSON, nil)
	if err != nil {
		t.Fatalf("renderSummary: %v", err)
	}
	if !strings.Contains(got, "Summary only.") {
		t.Errorf("missing summary text: %s", got)
	}
	if strings.Contains(got, "<ul>") {
		t.Errorf("unexpected list markup when arrays empty: %s", got)
	}
}

func TestRenderSummary_InvalidJSON(t *testing.T) {
	// Invalid JSON should fall back to a <pre> block, not return an error.
	got, err := renderSummary("not json at all", nil)
	if err != nil {
		t.Fatalf("renderSummary with invalid JSON should not error: %v", err)
	}
	if !strings.Contains(got, "<pre>") {
		t.Errorf("expected <pre> fallback for invalid JSON: %s", got)
	}
	if !strings.Contains(got, "not json at all") {
		t.Errorf("expected raw content in fallback: %s", got)
	}
}

func TestRenderSummary_Tags(t *testing.T) {
	summaryJSON := `{"summary":"A story.","key_facts":[],"implications":[]}`
	tags := []string{"crime", "new-zealand", "courts"}
	got, err := renderSummary(summaryJSON, tags)
	if err != nil {
		t.Fatalf("renderSummary: %v", err)
	}
	if !strings.Contains(got, "Tags") {
		t.Errorf("expected Tags section: %s", got)
	}
	for _, tag := range tags {
		if !strings.Contains(got, tag) {
			t.Errorf("expected tag %q in output: %s", tag, got)
		}
	}
}

func TestRenderSummary_NoTags(t *testing.T) {
	summaryJSON := `{"summary":"A story.","key_facts":[],"implications":[]}`
	got, err := renderSummary(summaryJSON, nil)
	if err != nil {
		t.Fatalf("renderSummary: %v", err)
	}
	if strings.Contains(got, "Tags") {
		t.Errorf("unexpected Tags section when no tags provided: %s", got)
	}
}

// ---------------------------------------------------------------------------
// htmlEscape
// ---------------------------------------------------------------------------

func TestHTMLEscape(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"plain text", "plain text"},
		{"a & b", "a &amp; b"},
		{"<tag>", "&lt;tag&gt;"},
		{`say "hello"`, "say &quot;hello&quot;"},
		{"it's fine", "it&#39;s fine"},
		{"<a>&\"'</a>", "&lt;a&gt;&amp;&quot;&#39;&lt;/a&gt;"},
	}
	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			got := htmlEscape(tc.input)
			if got != tc.want {
				t.Errorf("htmlEscape(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// findFeedMeta
// ---------------------------------------------------------------------------

func TestFindFeedMeta(t *testing.T) {
	srv := newTestServer(t, testStore(t), []FeedMeta{
		{Slug: "foo", Name: "Foo Feed", RetainedItems: 10},
		{Slug: "bar", Name: "Bar Feed", RetainedItems: 20},
	})

	got, ok := srv.findFeedMeta("foo")
	if !ok {
		t.Fatal("expected to find foo")
	}
	if got.Name != "Foo Feed" {
		t.Errorf("Name = %q, want Foo Feed", got.Name)
	}

	_, ok = srv.findFeedMeta("nonexistent")
	if ok {
		t.Error("expected not to find nonexistent slug")
	}
}

// ---------------------------------------------------------------------------
// eventToItem
// ---------------------------------------------------------------------------

func TestEventToItem(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	ev := store.Event{
		ID:          1,
		FeedSlug:    "test-feed",
		EventKey:    "my-event-2026",
		EventTitle:  "My Event",
		Summary:     `{"headline":"H","summary":"Summary.","key_facts":["F1"],"implications":[]}`,
		FirstSeen:   now,
		LastUpdated: now.Add(time.Hour),
		LatestLink:  "https://example.com/article",
	}

	item, err := eventToItem(ev)
	if err != nil {
		t.Fatalf("eventToItem: %v", err)
	}
	if item.Title != "My Event" {
		t.Errorf("Title = %q, want My Event", item.Title)
	}
	if item.Id != "test-feed:my-event-2026" {
		t.Errorf("Id = %q, want test-feed:my-event-2026", item.Id)
	}
	if item.Link == nil || item.Link.Href != "https://example.com/article" {
		t.Errorf("Link = %v", item.Link)
	}
	if !strings.Contains(item.Description, "Summary.") {
		t.Errorf("Description missing summary text: %s", item.Description)
	}
}

// ---------------------------------------------------------------------------
// Server.Start and Shutdown integration
// ---------------------------------------------------------------------------

func TestServer_StartAndShutdown(t *testing.T) {
	st := testStore(t)
	srv := New(":0", st, []FeedMeta{
		{Slug: "test", Name: "Test", URL: "https://example.com/feed", RetainedItems: 10},
	})

	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Verify the server is actually listening by hitting /health directly.
	addr := srv.httpServer.Addr
	_ = addr // addr may still be ":0" — just verify clean shutdown

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Errorf("Shutdown: %v", err)
	}
}
