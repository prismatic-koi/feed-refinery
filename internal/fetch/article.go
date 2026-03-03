package fetch

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/markusmobius/go-trafilatura"
)

// ArticleContent holds the extracted text and metadata from a fetched article.
type ArticleContent struct {
	Text  string // Plain text of the article body.
	Title string // Title extracted from the page (may differ from RSS title).
}

// ArticleFetcher fetches article HTML and extracts readable text content.
type ArticleFetcher struct {
	client *http.Client
}

// NewArticleFetcher creates an ArticleFetcher with the given HTTP timeout.
func NewArticleFetcher(httpTimeout time.Duration) *ArticleFetcher {
	return &ArticleFetcher{
		client: &http.Client{Timeout: httpTimeout},
	}
}

// Fetch retrieves the article at articleURL and extracts its text content.
func (a *ArticleFetcher) Fetch(ctx context.Context, articleURL string) (*ArticleContent, error) {
	parsed, err := url.Parse(articleURL)
	if err != nil {
		return nil, fmt.Errorf("parsing article URL %q: %w", articleURL, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, articleURL, nil)
	if err != nil {
		return nil, fmt.Errorf("creating request for %s: %w", articleURL, err)
	}
	req.Header.Set("User-Agent", "feed-refinery/1.0")
	req.Header.Set("Accept", "text/html,application/xhtml+xml")

	resp, err := a.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetching %s: %w", articleURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetching %s: HTTP %d %s", articleURL, resp.StatusCode, resp.Status)
	}

	// Limit body size to 10 MB to avoid unbounded memory use.
	body := io.LimitReader(resp.Body, 10<<20)

	return extractContent(body, parsed)
}

// extractContent runs trafilatura text extraction on the given HTML reader.
// Exported as a separate function to allow testing without HTTP.
func extractContent(r io.Reader, pageURL *url.URL) (*ArticleContent, error) {
	opts := trafilatura.Options{
		OriginalURL:    pageURL,
		EnableFallback: true,
		ExcludeComments: true,
	}

	result, err := trafilatura.Extract(r, opts)
	if err != nil {
		return nil, fmt.Errorf("extracting content: %w", err)
	}

	text := result.ContentText
	if text == "" {
		return nil, fmt.Errorf("no content extracted from %s", pageURL)
	}

	return &ArticleContent{
		Text:  text,
		Title: result.Metadata.Title,
	}, nil
}
