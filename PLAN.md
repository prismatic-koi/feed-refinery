# Feed Refinery — Project Plan

## Overview

A Go service that subscribes to RSS/Atom feeds, fetches full articles, runs them
through Claude to distil factual structured summaries, deduplicates follow-up
coverage using LLM-assigned event keys, and serves refined event-centric RSS feeds
via a built-in HTTP server.

## Goals

- **De-sensationalise**: Strip editorialising, speculation, and clickbait from news
- **Structure**: Produce consistent, scannable summaries with key facts and implications
- **Deduplicate**: Collapse multiple articles about the same event into one evolving summary
- **Filter** (post-MVP): Exclude topics the user doesn't care about, based on accumulated tags
- **Serve**: Output valid RSS feeds that any standard reader can subscribe to

## Architecture

```text
┌─────────────┐     ┌──────────────┐     ┌─────────────────┐     ┌───────────────┐
│  Scheduler   │────▶│  Feed Fetcher │────▶│ Content Extractor│────▶│ LLM Pipeline  │
│ (robfig/cron)│     │  (gofeed)     │     │ (go-trafilatura) │     │ (anthropic)   │
└─────────────┘     └──────────────┘     └─────────────────┘     └───────┬───────┘
                                                                          │
                                                                          ▼
┌─────────────┐     ┌──────────────┐     ┌─────────────────┐     ┌───────────────┐
│  RSS Reader  │◀────│  HTTP Server  │◀────│  Feed Generator  │◀────│   SQLite DB   │
│  (end user)  │     │  (chi)        │     │ (gorilla/feeds)  │     │ (events +     │
└─────────────┘     └──────────────┘     └─────────────────┘     │  articles +   │
                                                                  │  tags)        │
                                                                  └───────────────┘
```

## Processing Pipeline

```text
1. Fetch RSS/Atom feed → list of items
2. For each item, check DB by GUID: already seen? → skip
3. Fetch full article HTML from item link
4. Extract article text via go-trafilatura
5. LLM Call #1 — Classify & Summarise:
   - Input: full article text + recent event keys from this feed + existing tag list
   - Output: event_key, event_title, headline, summary, key_facts,
             implications, topics
6. Upsert tags: normalise topics, insert into tags table, link to article
7. Check DB: does event_key exist for this feed?
   a. NO → New event. Store event + article. Link tags to event. Done.
   b. YES → LLM Call #2 — Dedup Check:
      - Input: existing event summary + new article text
      - Output: has_new_info (bool), updated_summary, new_facts
      - If new info → update event summary, store article (is_new_info=true),
                       update event tags (union of all article tags)
      - If no new info → store article (is_new_info=false), skip in output feed
8. [FUTURE] Apply topic filter rules — exclude/include based on event tags
9. Regenerate output feed from events table
```

Most articles require only **one** LLM call (step 5). A second call is only needed
when an article matches an existing event — and even then it sends only one prior
summary, not a window of N summaries.

## Event-Centric Output

The output feed is built from the **events** table, not the articles table:

- Instead of 5 entries about the same story, the reader sees **one entry that evolves**
- The event summary accumulates facts as new articles arrive
- The link points to the most recent article with new information
- The published date reflects when the event was first seen; updated date tracks the latest update

## Project Structure

```text
feed-refinery/
├── cmd/
│   └── feed-refinery/
│       └── main.go                 # Entry point, wiring, graceful shutdown
├── internal/
│   ├── config/
│   │   └── config.go               # YAML config parsing & validation
│   ├── fetch/
│   │   ├── feed.go                 # RSS/Atom feed fetching & parsing (gofeed)
│   │   └── article.go              # Full article HTTP fetch + text extraction
│   ├── llm/
│   │   ├── client.go               # Anthropic client wrapper with retry/rate-limiting
│   │   ├── prompts.go              # Prompt templates for classification & dedup
│   │   └── types.go                # Structured JSON response types
│   ├── pipeline/
│   │   └── processor.go            # Per-feed processing pipeline orchestration
│   ├── store/
│   │   ├── store.go                # SQLite repository interface + implementation
│   │   └── migrations.go           # Schema creation & migrations
│   ├── server/
│   │   └── server.go               # HTTP server: output RSS feeds, health check
│   └── scheduler/
│       └── scheduler.go            # Cron-based per-feed poll scheduling
├── config.example.yaml
├── Dockerfile
├── go.mod
├── go.sum
├── PLAN.md
└── README.md
```

## Configuration

```yaml
server:
  address: ":8080"

anthropic:
  api_key: "${ANTHROPIC_API_KEY}"     # Env var substitution
  model: "claude-sonnet-4-20250514"
  max_tokens: 1024

storage:
  path: "./data/feed-refinery.db"

defaults:
  poll_interval: "30m"
  retained_items: 50                  # Events to keep in output feed

feeds:
  - name: "Ars Technica"
    url: "https://feeds.arstechnica.com/arstechnica/index"
    slug: "ars-technica"              # Output: /feeds/ars-technica.xml
    poll_interval: "15m"              # Override default
    retained_items: 75                # Override default
    # FUTURE: topic_filter:
    #   exclude: ["gaming", "entertainment"]
    #   include: ["security", "AI", "policy"]
```

Output feed URL pattern: `http://<host>:<port>/feeds/{slug}.xml`

## Database Schema

```sql
-- Events: one row per distinct real-world event/story
CREATE TABLE events (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    feed_slug    TEXT NOT NULL,
    event_key    TEXT NOT NULL,            -- LLM-assigned normalised event identifier
    event_title  TEXT NOT NULL,            -- Human-readable event title
    summary      TEXT NOT NULL,            -- Living structured summary (JSON)
    first_seen   DATETIME NOT NULL,
    last_updated DATETIME NOT NULL,
    latest_link  TEXT NOT NULL,            -- Link to most recent article with new info
    UNIQUE(feed_slug, event_key)
);

-- Articles: every article we've seen, linked to its event
CREATE TABLE articles (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    feed_slug       TEXT NOT NULL,
    guid            TEXT NOT NULL,          -- Original item GUID/link
    original_title  TEXT NOT NULL,
    original_link   TEXT NOT NULL,
    published_at    DATETIME,
    fetched_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    full_text       TEXT,                   -- Raw extracted article text
    event_id        INTEGER REFERENCES events(id),
    is_new_info     BOOLEAN NOT NULL DEFAULT 1,
    status          TEXT NOT NULL DEFAULT 'pending',  -- pending|processed|skipped|error
    error_message   TEXT,
    UNIQUE(feed_slug, guid)
);

-- Normalised tag storage for interest-based filtering
CREATE TABLE tags (
    id   INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE               -- Normalised lowercase tag
);

-- Article-level tags: source of truth from each LLM call
CREATE TABLE article_tags (
    article_id INTEGER NOT NULL REFERENCES articles(id),
    tag_id     INTEGER NOT NULL REFERENCES tags(id),
    PRIMARY KEY (article_id, tag_id)
);

-- Event-level tags: union of all article tags for this event
CREATE TABLE event_tags (
    event_id INTEGER NOT NULL REFERENCES events(id),
    tag_id   INTEGER NOT NULL REFERENCES tags(id),
    PRIMARY KEY (event_id, tag_id)
);

CREATE INDEX idx_events_feed_updated ON events(feed_slug, last_updated DESC);
CREATE INDEX idx_articles_feed_status ON articles(feed_slug, status);
CREATE INDEX idx_articles_event ON articles(event_id);
CREATE INDEX idx_tags_name ON tags(name);
CREATE INDEX idx_article_tags_tag ON article_tags(tag_id);
CREATE INDEX idx_event_tags_tag ON event_tags(tag_id);
```

## LLM Prompts

### Prompt 1 — Classify & Summarise

```text
System: You are a news distillation assistant. Given a news article, extract only
verifiable facts, remove sensationalist language and speculation, note important
implications that follow logically from stated facts, and assign a normalised
event key for deduplication.

You will receive a list of recent event keys from this feed source. If this
article is about one of those existing events, reuse that exact event key.
Otherwise, create a new one.

Event keys should be lowercase, hyphenated, specific, and stable. Format:
<brief-topic>-<distinguishing-detail>-<year>
Examples: "sec-coinbase-investigation-2026", "eu-ai-act-enforcement-2026"

You will also receive a list of existing tags. Reuse existing tags wherever
applicable for consistency. Only introduce a new tag when no existing tag fits.
Tags should be broad, reusable categories (e.g. "ai", "cybersecurity", "climate",
"regulation", "finance") — not article-specific phrases. Always lowercase.
Assign 2-5 tags per article.

Respond in JSON:
{
  "event_key": "string",
  "event_title": "Short factual event title",
  "headline": "Factual, non-sensational headline for this article",
  "summary": "2-4 sentence factual summary",
  "key_facts": ["fact 1", "fact 2"],
  "implications": ["implication 1"],
  "topics": ["tag1", "tag2"]
}
```

### Prompt 2 — Dedup & Update (only when event key matches)

```text
System: You are comparing a new article against an existing event summary.
Determine whether the new article provides substantively new factual information.
Minor rewordings, opinion pieces, or recaps do not count as new information.

If there IS new information, produce an updated summary incorporating the new facts.
If there is NOT new information, explain briefly why.

Respond in JSON:
{
  "has_new_info": true/false,
  "reason": "Brief explanation",
  "updated_summary": "Updated 2-4 sentence summary (only if has_new_info=true)",
  "new_facts": ["new fact 1"],
  "new_implications": ["new implication 1"]
}
```

## Dependencies

| Library | Purpose | Notes |
|---|---|---|
| `github.com/mmcdole/gofeed` | RSS/Atom/JSON Feed parsing | De facto standard |
| `github.com/gorilla/feeds` | RSS feed generation | May need extension for `content:encoded` |
| `github.com/markusmobius/go-trafilatura` | Article text extraction | Pure Go port of trafilatura |
| `github.com/anthropics/anthropic-sdk-go` | Claude API client | Official SDK, Go 1.22+ |
| `github.com/go-chi/chi/v5` | HTTP router | Lightweight, stdlib-compatible |
| `github.com/robfig/cron/v3` | Job scheduling | Standard cron expressions |
| `gopkg.in/yaml.v3` | YAML config parsing | |
| `modernc.org/sqlite` | Pure-Go SQLite driver | No CGO — clean Docker builds |

## Implementation Phases

### Phase 1 — Project Skeleton & Config
1. `go mod init`, install all dependencies
2. Config struct, YAML parsing, env var substitution, validation
3. `main.go` with signal handling and graceful shutdown skeleton

### Phase 2 — Storage Layer
4. SQLite connection setup with `modernc.org/sqlite`
5. Schema creation / auto-migration
6. Repository methods: insert/update events, insert articles, upsert tags, link
   tags to articles and events, query recent event keys, query existing tags,
   query events for feed output

### Phase 3 — Feed & Article Fetching
7. RSS feed fetcher — parse feed, return items
8. Article content extractor — HTTP fetch with timeouts + go-trafilatura

### Phase 4 — LLM Integration
9. Anthropic client wrapper with retry, rate-limiting, error handling
10. Prompt templates and structured JSON response parsing

### Phase 5 — Processing Pipeline
11. Pipeline orchestration: fetch → filter new → extract → classify → dedup → store
12. Event key matching: query recent keys, pass to LLM, handle match vs new
13. Tag management: upsert tags from LLM response, maintain article and event tag links
14. Concurrency: one goroutine per feed, configurable parallelism within a feed

### Phase 6 — Output Feed & HTTP Server
15. Feed generator: query events table → build RSS XML
16. HTTP server: `GET /feeds/{slug}.xml`, `GET /health`, index at `GET /`

### Phase 7 — Scheduling & Lifecycle
17. Cron scheduler: register per-feed jobs from config
18. Wire everything in `main.go`: config → store → scheduler → server → run

### Phase 8 — Packaging & Docs
19. Multi-stage Dockerfile (Go builder → alpine)
20. `config.example.yaml` with commented examples
21. `README.md` with setup, config reference, usage

### Future (Post-MVP)
- **Topic filtering**: Include/exclude rules in config applied against event tags in pipeline
- **Tag management UI/CLI**: Browse accumulated tags, merge synonyms, set filter rules
- **Metrics/observability**: Prometheus endpoint with article counts, LLM latency, errors
- **Feed health monitoring**: Detect dead/broken source feeds
- **OPML import**: Bulk feed setup from reader exports
- **Web UI**: Dashboard for events, feed status, processing history
- **Cross-feed dedup**: Collapse same event across different sources

## Design Decisions

| Decision | Rationale |
|---|---|
| Event-centric output feeds | One evolving entry per story is more useful than N repetitive articles |
| Event-key dedup via LLM | Low token cost: send list of keys (not summaries) as context |
| Two-step LLM pipeline | Most articles need 1 call; 2nd only for matched events |
| Normalised tag tables | Enables efficient querying, frequency analysis, and future filtering — avoids JSON array limitations |
| Tags at article AND event level | Articles capture per-article tags; events accumulate the union for complete topic coverage |
| Send existing tags to LLM | Promotes tag consistency and reuse across articles |
| Collect tags from day one | Cheap to extract during summarisation; avoids reprocessing when filtering ships |
| Pure-Go SQLite (modernc.org) | No CGO = simpler Docker builds, cross-compilation, CI |
| Per-feed goroutines | Feeds are independent; natural concurrency boundary |
| YAML config | Readable, supports nested structures, familiar |
