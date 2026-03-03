# feed-refinery

A self-hosted Go service that subscribes to RSS/Atom feeds, fetches full articles, runs them through Claude to produce factual structured summaries, deduplicates follow-up coverage, and serves event-centric RSS feeds you can subscribe to with any reader.

## What it does

- **Summarises**: strips editorialising, speculation, and clickbait — outputs clean key-facts + implications
- **Deduplicates**: collapses multiple articles about the same event into one evolving feed entry
- **Serves RSS**: one output feed per source, accessible at `/feeds/{slug}.xml`

## Requirements

- Go 1.22+ (or Docker)
- An [Anthropic API key](https://console.anthropic.com/)

## Quick start

```sh
# 1. Clone
git clone https://github.com/prismatic-koi/feed-refinery
cd feed-refinery

# 2. Copy and edit config
cp config.example.yaml config.yaml
$EDITOR config.yaml   # set ANTHROPIC_API_KEY or export it in env

# 3. Run
export ANTHROPIC_API_KEY=sk-ant-...
CGO_ENABLED=0 go run ./cmd/feed-refinery -config config.yaml
```

The service starts, immediately processes all configured feeds, then polls each feed on its configured interval.

## Docker

```sh
# Build
docker build -t feed-refinery .

# Run (bind-mount config and data directory)
docker run -d \
  --name feed-refinery \
  -p 8080:8080 \
  -e ANTHROPIC_API_KEY=sk-ant-... \
  -v "$PWD/config.yaml:/config.yaml:ro" \
  -v "$PWD/data:/data" \
  feed-refinery
```

## Configuration reference

```yaml
server:
  address: ":8080"              # HTTP listen address (default: :8080)

anthropic:
  api_key: "${ANTHROPIC_API_KEY}"   # API key — env var substitution supported
  model: "claude-sonnet-4-6"                # Model (default: claude-sonnet-4-6)
  max_tokens: 1024                  # Max tokens per response (default: 1024)

storage:
  path: "./data/feed-refinery.db"   # SQLite path (default: ./data/feed-refinery.db)

defaults:
  poll_interval: "30m"          # How often to poll feeds (default: 30m, min: 1m)
  retained_items: 50            # Events to keep in each output feed (default: 50)

feeds:
  - name: "Ars Technica"        # Human-readable display name
    url: "https://feeds.arstechnica.com/arstechnica/index"
    slug: "ars-technica"        # Output URL: /feeds/ars-technica.xml
    poll_interval: "15m"        # Per-feed override (optional)
    retained_items: 75          # Per-feed override (optional)
```

Environment variables of the form `${VAR_NAME}` anywhere in the YAML are expanded at load time.

## HTTP endpoints

| Endpoint | Description |
|---|---|
| `GET /feeds/{slug}.xml` | RSS 2.0 feed for the named source |
| `GET /` | Index page listing all configured feeds |
| `GET /health` | Health check — returns `200 OK` with `{"status":"ok"}` |

## How the pipeline works

```
Feed URL → parse items → filter seen GUIDs
  → fetch full article HTML → extract text (go-trafilatura)
  → LLM call 1: classify & summarise → assign event key + tags
  → check DB for existing event with that key
      new event  → insert event + link tags
      existing   → LLM call 2: dedup check
                     new info  → update event summary + tags
                     no info   → skip (article stored, not shown in feed)
```

Most articles require **one** LLM call. A second call is only made when an article matches an existing event key.

## Building from source

```sh
CGO_ENABLED=0 go build ./cmd/feed-refinery
CGO_ENABLED=0 go test ./...
```

`CGO_ENABLED=0` is required because the project uses `modernc.org/sqlite` (a pure-Go SQLite driver with no C dependencies).

## License

MIT
