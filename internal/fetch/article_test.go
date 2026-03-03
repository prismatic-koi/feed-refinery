package fetch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// testArticleHTML is a realistic HTML page with enough content for trafilatura
// to extract (needs to exceed the MinExtractedSize threshold of ~250 runes).
const testArticleHTML = `<!DOCTYPE html>
<html>
<head><title>Test Article Title</title></head>
<body>
<article>
<h1>Test Article Title</h1>
<p>The Securities and Exchange Commission announced on Monday that it has launched
a formal investigation into the cryptocurrency exchange's handling of customer
funds. The probe comes after months of speculation about potential regulatory
action in the digital assets space.</p>
<p>According to sources familiar with the matter, the investigation will focus on
whether the exchange properly segregated customer deposits from its own operating
funds. The SEC has been increasingly active in its oversight of cryptocurrency
platforms, having filed several enforcement actions in the past year.</p>
<p>Industry analysts say the investigation could have far-reaching implications
for how cryptocurrency exchanges operate in the United States. Several major
exchanges have already begun reviewing their compliance procedures in
anticipation of stricter regulatory requirements.</p>
<p>The exchange released a statement saying it is cooperating fully with the
investigation and maintains that all customer funds are properly accounted for.
The company's stock dropped 8% in after-hours trading following the announcement.</p>
</article>
</body>
</html>`

func TestArticleFetcher_Fetch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "feed-refinery/1.0" {
			t.Errorf("User-Agent = %q, want %q", r.Header.Get("User-Agent"), "feed-refinery/1.0")
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(testArticleHTML))
	}))
	defer srv.Close()

	fetcher := NewArticleFetcher(10 * time.Second)
	content, err := fetcher.Fetch(context.Background(), srv.URL+"/article")
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	if content.Text == "" {
		t.Fatal("expected non-empty text")
	}
	if !strings.Contains(content.Text, "Securities and Exchange Commission") {
		t.Errorf("text does not contain expected content: %q", content.Text[:min(len(content.Text), 200)])
	}
}

func TestArticleFetcher_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "gone", http.StatusGone)
	}))
	defer srv.Close()

	fetcher := NewArticleFetcher(10 * time.Second)
	_, err := fetcher.Fetch(context.Background(), srv.URL)
	if err == nil {
		t.Fatal("expected error for 410 response")
	}
	if !strings.Contains(err.Error(), "410") {
		t.Errorf("error = %q, expected to contain 410", err.Error())
	}
}

func TestArticleFetcher_CancelledContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(testArticleHTML))
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	fetcher := NewArticleFetcher(10 * time.Second)
	_, err := fetcher.Fetch(ctx, srv.URL)
	if err == nil {
		t.Fatal("expected error for cancelled context")
	}
}

func TestExtractContent_InvalidHTML(t *testing.T) {
	// Non-HTML input should fail extraction.
	u, _ := url.Parse("https://example.com")

	_, err := extractContent(strings.NewReader(""), u)
	if err == nil {
		t.Fatal("expected error for empty input")
	}
}

func TestExtractContent_ValidArticle(t *testing.T) {
	u, _ := url.Parse("https://example.com/article")

	content, err := extractContent(strings.NewReader(testArticleHTML), u)
	if err != nil {
		t.Fatalf("extractContent: %v", err)
	}
	if content.Text == "" {
		t.Fatal("expected non-empty text")
	}
	if !strings.Contains(content.Text, "investigation") {
		t.Errorf("extracted text missing expected content")
	}
}

func TestArticleFetcher_InvalidURL(t *testing.T) {
	fetcher := NewArticleFetcher(10 * time.Second)
	_, err := fetcher.Fetch(context.Background(), "http://localhost:1/nonexistent")
	if err == nil {
		t.Fatal("expected error for unreachable URL")
	}
}
