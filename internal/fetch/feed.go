// Package fetch handles RSS/Atom feed parsing and full article text extraction.
package fetch

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/mmcdole/gofeed"
)

// FeedItem represents a single item from a parsed RSS/Atom feed, containing
// only the fields the pipeline needs.
type FeedItem struct {
	GUID        string
	Title       string
	Link        string
	Description string // RSS description/snippet; used as fallback when full-text fetch fails.
	PublishedAt *time.Time
}

// FeedFetcher fetches and parses RSS/Atom feeds.
type FeedFetcher struct {
	parser *gofeed.Parser
}

// NewFeedFetcher creates a FeedFetcher with sensible defaults.
func NewFeedFetcher(httpTimeout time.Duration) *FeedFetcher {
	parser := gofeed.NewParser()
	parser.UserAgent = "feed-refinery/1.0"
	parser.Client = &http.Client{Timeout: httpTimeout}
	return &FeedFetcher{parser: parser}
}

// Fetch retrieves and parses the feed at the given URL, returning a list of
// items. The context is used for cancellation.
func (f *FeedFetcher) Fetch(ctx context.Context, feedURL string) ([]FeedItem, error) {
	feed, err := f.parser.ParseURLWithContext(feedURL, ctx)
	if err != nil {
		return nil, fmt.Errorf("parsing feed %s: %w", feedURL, err)
	}

	items := make([]FeedItem, 0, len(feed.Items))
	for _, item := range feed.Items {
		fi := FeedItem{
			GUID:        itemGUID(item),
			Title:       item.Title,
			Link:        item.Link,
			Description: item.Description,
			PublishedAt: item.PublishedParsed,
		}
		items = append(items, fi)
	}

	return items, nil
}

// itemGUID returns the best unique identifier for a feed item. Falls back to
// the item link if no GUID is set.
func itemGUID(item *gofeed.Item) string {
	if item.GUID != "" {
		return item.GUID
	}
	return item.Link
}
