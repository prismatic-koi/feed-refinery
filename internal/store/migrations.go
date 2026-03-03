// Package store provides SQLite-backed persistence for events, articles, and
// tags. It uses modernc.org/sqlite (pure Go, no CGO) via database/sql.
package store

import (
	"context"
	"database/sql"
	"fmt"
)

// schemaVersion is incremented when the schema changes. Each version maps to
// an entry in the migrations slice.
const schemaVersion = 1

// migration represents a single schema migration step.
type migration struct {
	version     int
	description string
	sql         string
}

// migrations is the ordered list of schema migrations. Each entry's index+1
// corresponds to its version number.
var migrations = []migration{
	{
		version:     1,
		description: "initial schema: events, articles, tags, join tables, indexes",
		sql: `
-- Events: one row per distinct real-world event/story
CREATE TABLE events (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    feed_slug    TEXT NOT NULL,
    event_key    TEXT NOT NULL,
    event_title  TEXT NOT NULL,
    summary      TEXT NOT NULL,
    first_seen   DATETIME NOT NULL,
    last_updated DATETIME NOT NULL,
    latest_link  TEXT NOT NULL,
    UNIQUE(feed_slug, event_key)
);

-- Articles: every article we've seen, linked to its event
CREATE TABLE articles (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    feed_slug       TEXT NOT NULL,
    guid            TEXT NOT NULL,
    original_title  TEXT NOT NULL,
    original_link   TEXT NOT NULL,
    published_at    DATETIME,
    fetched_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    full_text       TEXT,
    event_id        INTEGER REFERENCES events(id),
    is_new_info     BOOLEAN NOT NULL DEFAULT 1,
    status          TEXT NOT NULL DEFAULT 'pending',
    error_message   TEXT,
    UNIQUE(feed_slug, guid)
);

-- Normalised tag storage for interest-based filtering
CREATE TABLE tags (
    id   INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE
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
`,
	},
}

// Migrate brings the database schema up to the latest version. It creates the
// schema_version tracking table if it does not exist, then applies any
// outstanding migrations in order.
func Migrate(ctx context.Context, db *sql.DB) error {
	// Ensure the version-tracking table exists.
	if _, err := db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_version (
			version INTEGER NOT NULL
		)`,
	); err != nil {
		return fmt.Errorf("creating schema_version table: %w", err)
	}

	current, err := currentVersion(ctx, db)
	if err != nil {
		return fmt.Errorf("reading schema version: %w", err)
	}

	for _, m := range migrations {
		if m.version <= current {
			continue
		}

		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("beginning migration %d tx: %w", m.version, err)
		}

		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("applying migration %d (%s): %w", m.version, m.description, err)
		}

		if current == 0 {
			_, err = tx.ExecContext(ctx, `INSERT INTO schema_version (version) VALUES (?)`, m.version)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE schema_version SET version = ?`, m.version)
		}
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("updating schema version to %d: %w", m.version, err)
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("committing migration %d: %w", m.version, err)
		}

		current = m.version
	}

	return nil
}

// currentVersion returns the current schema version, or 0 if no migrations
// have been applied yet.
func currentVersion(ctx context.Context, db *sql.DB) (int, error) {
	var version int
	err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version)
	if err != nil {
		return 0, err
	}
	return version, nil
}
