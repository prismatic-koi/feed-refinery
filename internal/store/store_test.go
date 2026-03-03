package store

import (
	"context"
	"testing"
	"time"
)

// testStore returns a Store backed by an in-memory SQLite database.
func testStore(t *testing.T) Store {
	t.Helper()
	ctx := context.Background()
	s, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("opening test store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestOpen_InMemory(t *testing.T) {
	s := testStore(t)
	if s == nil {
		t.Fatal("expected non-nil store")
	}
}

func TestMigrate_Idempotent(t *testing.T) {
	ctx := context.Background()
	// Open runs Migrate internally. Open a second time on the same db to
	// verify idempotency. Use a temp file for this.
	dir := t.TempDir()
	path := dir + "/test.db"

	s1, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	_ = s1.Close()

	s2, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("second open (idempotent migration): %v", err)
	}
	_ = s2.Close()
}

func TestInsertAndQueryEvent(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)

	now := time.Now().Truncate(time.Second)
	event := &Event{
		FeedSlug:    "test-feed",
		EventKey:    "sec-probe-2026",
		EventTitle:  "SEC Launches Probe",
		Summary:     `{"summary":"The SEC is investigating."}`,
		FirstSeen:   now,
		LastUpdated: now,
		LatestLink:  "https://example.com/article-1",
	}

	id, err := s.InsertEvent(ctx, event)
	if err != nil {
		t.Fatalf("InsertEvent: %v", err)
	}
	if id < 1 {
		t.Fatalf("expected positive id, got %d", id)
	}

	// Query by key.
	got, err := s.EventByKey(ctx, "test-feed", "sec-probe-2026")
	if err != nil {
		t.Fatalf("EventByKey: %v", err)
	}
	if got == nil {
		t.Fatal("expected event, got nil")
	}
	if got.EventTitle != "SEC Launches Probe" {
		t.Errorf("title = %q, want %q", got.EventTitle, "SEC Launches Probe")
	}
	if got.Summary != `{"summary":"The SEC is investigating."}` {
		t.Errorf("summary = %q", got.Summary)
	}

	// Missing key returns nil.
	missing, err := s.EventByKey(ctx, "test-feed", "nonexistent")
	if err != nil {
		t.Fatalf("EventByKey (missing): %v", err)
	}
	if missing != nil {
		t.Fatalf("expected nil for missing key, got %+v", missing)
	}
}

func TestUpdateEventSummary(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)

	now := time.Now().Truncate(time.Second)
	event := &Event{
		FeedSlug:    "test-feed",
		EventKey:    "update-test-2026",
		EventTitle:  "Original Title",
		Summary:     "original summary",
		FirstSeen:   now,
		LastUpdated: now,
		LatestLink:  "https://example.com/1",
	}
	id, err := s.InsertEvent(ctx, event)
	if err != nil {
		t.Fatalf("InsertEvent: %v", err)
	}

	later := now.Add(1 * time.Hour)
	err = s.UpdateEventSummary(ctx, id, "updated summary", "https://example.com/2", "Updated Title", later)
	if err != nil {
		t.Fatalf("UpdateEventSummary: %v", err)
	}

	got, err := s.EventByKey(ctx, "test-feed", "update-test-2026")
	if err != nil {
		t.Fatalf("EventByKey: %v", err)
	}
	if got.Summary != "updated summary" {
		t.Errorf("summary = %q, want %q", got.Summary, "updated summary")
	}
	if got.LatestLink != "https://example.com/2" {
		t.Errorf("latest_link = %q", got.LatestLink)
	}
	if got.EventTitle != "Updated Title" {
		t.Errorf("event_title = %q, want %q", got.EventTitle, "Updated Title")
	}
}

func TestRecentEventKeys(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)

	now := time.Now().Truncate(time.Second)
	for i, key := range []string{"event-a", "event-b", "event-c"} {
		_, err := s.InsertEvent(ctx, &Event{
			FeedSlug:    "feed",
			EventKey:    key,
			EventTitle:  key,
			Summary:     "s",
			FirstSeen:   now.Add(time.Duration(i) * time.Hour),
			LastUpdated: now.Add(time.Duration(i) * time.Hour),
			LatestLink:  "https://example.com/" + key,
		})
		if err != nil {
			t.Fatalf("InsertEvent(%s): %v", key, err)
		}
	}

	keys, err := s.RecentEventKeys(ctx, "feed", 2)
	if err != nil {
		t.Fatalf("RecentEventKeys: %v", err)
	}
	if len(keys) != 2 {
		t.Fatalf("expected 2 keys, got %d", len(keys))
	}
	// Most recent first.
	if keys[0] != "event-c" || keys[1] != "event-b" {
		t.Errorf("keys = %v, want [event-c, event-b]", keys)
	}
}

func TestEventsForFeed(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)

	now := time.Now().Truncate(time.Second)
	for i, key := range []string{"event-x", "event-y"} {
		_, err := s.InsertEvent(ctx, &Event{
			FeedSlug:    "myfeed",
			EventKey:    key,
			EventTitle:  key,
			Summary:     "summary",
			FirstSeen:   now.Add(time.Duration(i) * time.Hour),
			LastUpdated: now.Add(time.Duration(i) * time.Hour),
			LatestLink:  "https://example.com/" + key,
		})
		if err != nil {
			t.Fatalf("InsertEvent: %v", err)
		}
	}

	events, err := s.EventsForFeed(ctx, "myfeed", 10)
	if err != nil {
		t.Fatalf("EventsForFeed: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 events, got %d", len(events))
	}
	// Most recent first.
	if events[0].EventKey != "event-y" {
		t.Errorf("first event = %q, want event-y", events[0].EventKey)
	}

	// Different feed slug returns nothing.
	other, err := s.EventsForFeed(ctx, "other-feed", 10)
	if err != nil {
		t.Fatalf("EventsForFeed (other): %v", err)
	}
	if len(other) != 0 {
		t.Errorf("expected 0 events for other feed, got %d", len(other))
	}
}

func TestInsertArticle_And_Exists(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)

	article := &Article{
		FeedSlug:      "feed",
		GUID:          "guid-123",
		OriginalTitle: "Breaking News",
		OriginalLink:  "https://example.com/news",
		Status:        "pending",
	}
	id, err := s.InsertArticle(ctx, article)
	if err != nil {
		t.Fatalf("InsertArticle: %v", err)
	}
	if id < 1 {
		t.Fatalf("expected positive id, got %d", id)
	}

	exists, err := s.ArticleExists(ctx, "feed", "guid-123")
	if err != nil {
		t.Fatalf("ArticleExists: %v", err)
	}
	if !exists {
		t.Error("expected article to exist")
	}

	notExists, err := s.ArticleExists(ctx, "feed", "guid-999")
	if err != nil {
		t.Fatalf("ArticleExists (missing): %v", err)
	}
	if notExists {
		t.Error("expected article to not exist")
	}
}

func TestInsertArticle_DuplicateGUID(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)

	article := &Article{
		FeedSlug:      "feed",
		GUID:          "dup-guid",
		OriginalTitle: "First",
		OriginalLink:  "https://example.com/1",
		Status:        "pending",
	}
	_, err := s.InsertArticle(ctx, article)
	if err != nil {
		t.Fatalf("first InsertArticle: %v", err)
	}

	// Second insert with same feed_slug + guid should fail.
	_, err = s.InsertArticle(ctx, article)
	if err == nil {
		t.Fatal("expected error on duplicate guid, got nil")
	}
}

func TestUpdateArticleStatus(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)

	// Create event first so we can link.
	now := time.Now().Truncate(time.Second)
	eventID, err := s.InsertEvent(ctx, &Event{
		FeedSlug: "feed", EventKey: "ev-1", EventTitle: "EV",
		Summary: "s", FirstSeen: now, LastUpdated: now, LatestLink: "https://example.com",
	})
	if err != nil {
		t.Fatalf("InsertEvent: %v", err)
	}

	artID, err := s.InsertArticle(ctx, &Article{
		FeedSlug: "feed", GUID: "art-1", OriginalTitle: "T",
		OriginalLink: "https://example.com", Status: "pending",
	})
	if err != nil {
		t.Fatalf("InsertArticle: %v", err)
	}

	err = s.UpdateArticleStatus(ctx, artID, "processed", nil, &eventID, true)
	if err != nil {
		t.Fatalf("UpdateArticleStatus: %v", err)
	}

	// Verify via pending (should be empty now).
	pending, err := s.PendingArticles(ctx, "feed")
	if err != nil {
		t.Fatalf("PendingArticles: %v", err)
	}
	if len(pending) != 0 {
		t.Errorf("expected 0 pending, got %d", len(pending))
	}
}

func TestUpdateArticleFullText(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)

	artID, err := s.InsertArticle(ctx, &Article{
		FeedSlug: "feed", GUID: "ft-1", OriginalTitle: "T",
		OriginalLink: "https://example.com", Status: "pending",
	})
	if err != nil {
		t.Fatalf("InsertArticle: %v", err)
	}

	err = s.UpdateArticleFullText(ctx, artID, "The full article text goes here.")
	if err != nil {
		t.Fatalf("UpdateArticleFullText: %v", err)
	}

	// Verify by reading pending articles.
	articles, err := s.PendingArticles(ctx, "feed")
	if err != nil {
		t.Fatalf("PendingArticles: %v", err)
	}
	if len(articles) != 1 {
		t.Fatalf("expected 1 pending, got %d", len(articles))
	}
	if articles[0].FullText == nil || *articles[0].FullText != "The full article text goes here." {
		t.Errorf("full_text = %v", articles[0].FullText)
	}
}

func TestPendingArticles(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)

	// Insert two pending, one processed.
	for _, guid := range []string{"p1", "p2"} {
		_, err := s.InsertArticle(ctx, &Article{
			FeedSlug: "feed", GUID: guid, OriginalTitle: "T",
			OriginalLink: "https://example.com", Status: "pending",
		})
		if err != nil {
			t.Fatalf("InsertArticle(%s): %v", guid, err)
		}
	}
	id3, err := s.InsertArticle(ctx, &Article{
		FeedSlug: "feed", GUID: "done", OriginalTitle: "T",
		OriginalLink: "https://example.com", Status: "pending",
	})
	if err != nil {
		t.Fatalf("InsertArticle(done): %v", err)
	}
	_ = s.UpdateArticleStatus(ctx, id3, "processed", nil, nil, false)

	pending, err := s.PendingArticles(ctx, "feed")
	if err != nil {
		t.Fatalf("PendingArticles: %v", err)
	}
	if len(pending) != 2 {
		t.Errorf("expected 2 pending, got %d", len(pending))
	}
}

func TestUpsertTag(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)

	id1, err := s.UpsertTag(ctx, "AI")
	if err != nil {
		t.Fatalf("UpsertTag: %v", err)
	}
	if id1 < 1 {
		t.Fatalf("expected positive id, got %d", id1)
	}

	// Upserting same tag (different case) returns same ID.
	id2, err := s.UpsertTag(ctx, "ai")
	if err != nil {
		t.Fatalf("UpsertTag (repeat): %v", err)
	}
	if id1 != id2 {
		t.Errorf("expected same id %d, got %d", id1, id2)
	}

	// Empty tag should error.
	_, err = s.UpsertTag(ctx, "  ")
	if err == nil {
		t.Fatal("expected error for empty tag")
	}
}

func TestAllTags(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)

	for _, name := range []string{"cybersecurity", "ai", "finance"} {
		if _, err := s.UpsertTag(ctx, name); err != nil {
			t.Fatalf("UpsertTag(%s): %v", name, err)
		}
	}

	tags, err := s.AllTags(ctx)
	if err != nil {
		t.Fatalf("AllTags: %v", err)
	}
	// Migration v2 pre-seeds canonical tags; assert that our 3 upserted tags are
	// present in the result (which is sorted by name).
	found := make(map[string]bool)
	for _, tag := range tags {
		found[tag.Name] = true
	}
	for _, want := range []string{"ai", "cybersecurity", "finance"} {
		if !found[want] {
			t.Errorf("tag %q not found in AllTags result", want)
		}
	}
	// Sanity-check sort order: result must be sorted by name.
	for i := 1; i < len(tags); i++ {
		if tags[i].Name < tags[i-1].Name {
			t.Errorf("AllTags result not sorted at index %d: %q < %q", i, tags[i].Name, tags[i-1].Name)
		}
	}
}

func TestLinkArticleTags(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)

	artID, err := s.InsertArticle(ctx, &Article{
		FeedSlug: "feed", GUID: "tag-art", OriginalTitle: "T",
		OriginalLink: "https://example.com", Status: "pending",
	})
	if err != nil {
		t.Fatalf("InsertArticle: %v", err)
	}

	tagID1, _ := s.UpsertTag(ctx, "ai")
	tagID2, _ := s.UpsertTag(ctx, "regulation")

	err = s.LinkArticleTags(ctx, artID, []int64{tagID1, tagID2})
	if err != nil {
		t.Fatalf("LinkArticleTags: %v", err)
	}

	// Linking again should not error (INSERT OR IGNORE).
	err = s.LinkArticleTags(ctx, artID, []int64{tagID1})
	if err != nil {
		t.Fatalf("LinkArticleTags (idempotent): %v", err)
	}
}

func TestLinkEventTags_And_TagsForEvent(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)

	now := time.Now().Truncate(time.Second)
	eventID, err := s.InsertEvent(ctx, &Event{
		FeedSlug: "feed", EventKey: "tagged-ev", EventTitle: "Tagged",
		Summary: "s", FirstSeen: now, LastUpdated: now, LatestLink: "https://example.com",
	})
	if err != nil {
		t.Fatalf("InsertEvent: %v", err)
	}

	tagID1, _ := s.UpsertTag(ctx, "climate")
	tagID2, _ := s.UpsertTag(ctx, "policy")

	err = s.LinkEventTags(ctx, eventID, []int64{tagID1, tagID2})
	if err != nil {
		t.Fatalf("LinkEventTags: %v", err)
	}

	tags, err := s.TagsForEvent(ctx, eventID)
	if err != nil {
		t.Fatalf("TagsForEvent: %v", err)
	}
	if len(tags) != 2 {
		t.Fatalf("expected 2 tags, got %d", len(tags))
	}
	// Sorted by name.
	if tags[0].Name != "climate" || tags[1].Name != "policy" {
		t.Errorf("tags = %v", tags)
	}

	// Linking again is idempotent.
	err = s.LinkEventTags(ctx, eventID, []int64{tagID1})
	if err != nil {
		t.Fatalf("LinkEventTags (idempotent): %v", err)
	}
}

func TestLinkTags_EmptySlice(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)

	// Should be no-ops, not errors.
	err := s.LinkArticleTags(ctx, 999, nil)
	if err != nil {
		t.Fatalf("LinkArticleTags(nil): %v", err)
	}
	err = s.LinkEventTags(ctx, 999, nil)
	if err != nil {
		t.Fatalf("LinkEventTags(nil): %v", err)
	}
}

func TestOpen_CreatesDirectory(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := dir + "/nested/deep/test.db"

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open with nested path: %v", err)
	}
	_ = s.Close()
}

func TestUniqueEventConstraint(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)

	now := time.Now().Truncate(time.Second)
	event := &Event{
		FeedSlug: "feed", EventKey: "dup-key", EventTitle: "Title",
		Summary: "s", FirstSeen: now, LastUpdated: now, LatestLink: "https://example.com",
	}

	_, err := s.InsertEvent(ctx, event)
	if err != nil {
		t.Fatalf("first InsertEvent: %v", err)
	}

	// Same feed_slug + event_key should fail.
	_, err = s.InsertEvent(ctx, event)
	if err == nil {
		t.Fatal("expected error on duplicate event key, got nil")
	}
}
