// Package fetch handles RSS/Atom feed parsing and full article text extraction.
package fetch

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/mmcdole/gofeed"
)

// FeedResult is the parsed output of a feed fetch: the list of items plus
// feed-level metadata.
type FeedResult struct {
	Items    []FeedItem
	ImageURL string // Channel image or Atom icon URL, empty if not present.
}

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

// Fetch retrieves and parses the feed at the given URL, returning a FeedResult
// with the list of items and feed-level metadata. The context is used for
// cancellation.
func (f *FeedFetcher) Fetch(ctx context.Context, feedURL string) ([]FeedItem, error) {
	result, err := f.FetchWithMeta(ctx, feedURL)
	if err != nil {
		return nil, err
	}
	return result.Items, nil
}

// FetchWithMeta retrieves and parses the feed, returning items plus feed-level
// metadata such as the channel image URL.
func (f *FeedFetcher) FetchWithMeta(ctx context.Context, feedURL string) (FeedResult, error) {
	feed, err := f.parser.ParseURLWithContext(feedURL, ctx)
	if err != nil {
		return FeedResult{}, fmt.Errorf("parsing feed %s: %w", feedURL, err)
	}

	items := make([]FeedItem, 0, len(feed.Items))
	for _, item := range feed.Items {
		// Prefer item.Description (RSS <description>); fall back to
		// item.Content (RSS <content:encoded> / Atom <content>) so that feeds
		// like Medium which omit <description> but include <content:encoded>
		// still have usable text for the SkipContentFetch path.
		desc := item.Description
		if desc == "" {
			desc = item.Content
		}
		fi := FeedItem{
			GUID:        itemGUID(item),
			Title:       item.Title,
			Link:        item.Link,
			Description: desc,
			PublishedAt: item.PublishedParsed,
		}
		items = append(items, fi)
	}

	var imageURL string
	if feed.Image != nil && feed.Image.URL != "" {
		imageURL = feed.Image.URL
	}

	return FeedResult{Items: items, ImageURL: imageURL}, nil
}

// itemGUID returns the best unique identifier for a feed item. Falls back to
// the item link if no GUID is set.
func itemGUID(item *gofeed.Item) string {
	if item.GUID != "" {
		return item.GUID
	}
	return item.Link
}
