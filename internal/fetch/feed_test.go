package fetch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const testRSSFeed = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>Test Feed</title>
    <link>https://example.com</link>
    <item>
      <title>First Article</title>
      <link>https://example.com/first</link>
      <guid>guid-1</guid>
      <pubDate>Mon, 01 Jan 2026 12:00:00 +0000</pubDate>
    </item>
    <item>
      <title>Second Article</title>
      <link>https://example.com/second</link>
      <guid>guid-2</guid>
    </item>
  </channel>
</rss>`

const testAtomFeed = `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <title>Atom Feed</title>
  <entry>
    <title>Atom Entry</title>
    <link href="https://example.com/atom-entry"/>
    <id>atom-id-1</id>
    <updated>2026-01-15T10:00:00Z</updated>
  </entry>
</feed>`

func TestFeedFetcher_RSS(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(testRSSFeed))
	}))
	defer srv.Close()

	fetcher := NewFeedFetcher(10 * time.Second)
	items, err := fetcher.Fetch(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}

	// First item.
	if items[0].GUID != "guid-1" {
		t.Errorf("item[0].GUID = %q, want %q", items[0].GUID, "guid-1")
	}
	if items[0].Title != "First Article" {
		t.Errorf("item[0].Title = %q", items[0].Title)
	}
	if items[0].Link != "https://example.com/first" {
		t.Errorf("item[0].Link = %q", items[0].Link)
	}
	if items[0].PublishedAt == nil {
		t.Error("item[0].PublishedAt is nil")
	}

	// Second item -- no pubDate.
	if items[1].GUID != "guid-2" {
		t.Errorf("item[1].GUID = %q", items[1].GUID)
	}
	if items[1].PublishedAt != nil {
		t.Error("item[1].PublishedAt should be nil")
	}
}

func TestFeedFetcher_Atom(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/atom+xml")
		w.Write([]byte(testAtomFeed))
	}))
	defer srv.Close()

	fetcher := NewFeedFetcher(10 * time.Second)
	items, err := fetcher.Fetch(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	if len(items) != 1 {
		t.Fatalf("expected 1 item, got %d", len(items))
	}
	if items[0].GUID != "atom-id-1" {
		t.Errorf("GUID = %q, want %q", items[0].GUID, "atom-id-1")
	}
	if items[0].Link != "https://example.com/atom-entry" {
		t.Errorf("Link = %q", items[0].Link)
	}
}

func TestFeedFetcher_GUIDFallsBackToLink(t *testing.T) {
	feedXML := `<?xml version="1.0"?>
<rss version="2.0">
  <channel>
    <title>No GUID Feed</title>
    <item>
      <title>No GUID Item</title>
      <link>https://example.com/no-guid</link>
    </item>
  </channel>
</rss>`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(feedXML))
	}))
	defer srv.Close()

	fetcher := NewFeedFetcher(10 * time.Second)
	items, err := fetcher.Fetch(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	if len(items) != 1 {
		t.Fatalf("expected 1 item, got %d", len(items))
	}
	if items[0].GUID != "https://example.com/no-guid" {
		t.Errorf("GUID = %q, want link fallback", items[0].GUID)
	}
}

func TestFeedFetcher_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	fetcher := NewFeedFetcher(10 * time.Second)
	_, err := fetcher.Fetch(context.Background(), srv.URL)
	if err == nil {
		t.Fatal("expected error for 404 response")
	}
}

func TestFeedFetcher_InvalidURL(t *testing.T) {
	fetcher := NewFeedFetcher(10 * time.Second)
	_, err := fetcher.Fetch(context.Background(), "http://localhost:1/nonexistent")
	if err == nil {
		t.Fatal("expected error for unreachable URL")
	}
}

func TestFeedFetcher_CancelledContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(testRSSFeed))
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Cancel immediately.

	fetcher := NewFeedFetcher(10 * time.Second)
	_, err := fetcher.Fetch(ctx, srv.URL)
	if err == nil {
		t.Fatal("expected error for cancelled context")
	}
}

func TestFeedFetcher_UserAgent(t *testing.T) {
	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		w.Write([]byte(testRSSFeed))
	}))
	defer srv.Close()

	fetcher := NewFeedFetcher(10 * time.Second)
	_, _ = fetcher.Fetch(context.Background(), srv.URL)

	if gotUA != "feed-refinery/1.0" {
		t.Errorf("User-Agent = %q, want %q", gotUA, "feed-refinery/1.0")
	}
}
