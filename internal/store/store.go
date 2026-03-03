package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // Pure-Go SQLite driver.
)

// Event represents a deduplicated real-world event/story.
type Event struct {
	ID          int64
	FeedSlug    string
	EventKey    string
	EventTitle  string
	Summary     string // Structured JSON summary.
	FirstSeen   time.Time
	LastUpdated time.Time
	LatestLink  string
	Tags        []string // Topic tags associated with this event.
}

// Article represents a single fetched news article.
type Article struct {
	ID             int64
	FeedSlug       string
	GUID           string
	OriginalTitle  string
	OriginalLink   string
	RSSDescription string // In-memory only: RSS description/snippet for fallback text extraction.
	PublishedAt    *time.Time
	FetchedAt      time.Time
	FullText       *string
	EventID        *int64
	IsNewInfo      bool
	Status         string // pending | processed | skipped | error
	ErrorMessage   *string
}

// Tag represents a normalised topic tag.
type Tag struct {
	ID   int64
	Name string
}

// Store defines the persistence interface for feed-refinery.
type Store interface {
	// Close releases the underlying database connection.
	Close() error

	// --- Events ---

	// InsertEvent creates a new event and returns its ID.
	InsertEvent(ctx context.Context, e *Event) (int64, error)

	// UpdateEventSummary updates the living summary, latest link, last_updated,
	// and title for an existing event.
	UpdateEventSummary(ctx context.Context, id int64, summary, latestLink, eventTitle string, lastUpdated time.Time) error

	// EventByKey returns the event for a given feed slug and event key, or nil
	// if no such event exists.
	EventByKey(ctx context.Context, feedSlug, eventKey string) (*Event, error)

	// RecentEventKeys returns the event keys for the most recent N events in a
	// feed, ordered by last_updated descending. Used to provide context to the
	// LLM for event-key reuse.
	RecentEventKeys(ctx context.Context, feedSlug string, limit int) ([]string, error)

	// EventsForFeed returns the most recent N events for a feed, ordered by
	// last_updated descending. Used to build the output RSS feed.
	EventsForFeed(ctx context.Context, feedSlug string, limit int) ([]Event, error)

	// --- Articles ---

	// InsertArticle creates a new article and returns its ID.
	InsertArticle(ctx context.Context, a *Article) (int64, error)

	// ArticleExists returns true if an article with the given feed slug and
	// GUID has already been stored.
	ArticleExists(ctx context.Context, feedSlug, guid string) (bool, error)

	// UpdateArticleStatus sets the processing status (and optional error
	// message) for an article. It also sets event_id and is_new_info when the
	// article has been fully processed.
	UpdateArticleStatus(ctx context.Context, id int64, status string, errorMessage *string, eventID *int64, isNewInfo bool) error

	// UpdateArticleFullText stores the extracted article text.
	UpdateArticleFullText(ctx context.Context, id int64, fullText string) error

	// PendingArticles returns articles in 'pending' status for a feed.
	PendingArticles(ctx context.Context, feedSlug string) ([]Article, error)

	// ResetErrorArticles resets articles in 'error' status back to 'pending'
	// for the given feed so they are retried on the next run. It returns the
	// number of articles reset.
	ResetErrorArticles(ctx context.Context, feedSlug string) (int64, error)

	// --- Tags ---

	// UpsertTag inserts a tag if it does not exist, and returns its ID either
	// way.
	UpsertTag(ctx context.Context, name string) (int64, error)

	// AllTags returns every tag in the database, ordered by name.
	AllTags(ctx context.Context) ([]Tag, error)

	// LinkArticleTags creates associations between an article and a set of tag
	// IDs. Existing links are silently ignored.
	LinkArticleTags(ctx context.Context, articleID int64, tagIDs []int64) error

	// LinkEventTags creates associations between an event and a set of tag
	// IDs. Existing links are silently ignored.
	LinkEventTags(ctx context.Context, eventID int64, tagIDs []int64) error

	// TagsForEvent returns all tags associated with an event.
	TagsForEvent(ctx context.Context, eventID int64) ([]Tag, error)
}

// sqliteStore is the SQLite-backed implementation of Store.
type sqliteStore struct {
	db *sql.DB
}

// Open creates or opens a SQLite database at the given path, applies any
// pending migrations, and returns a Store ready for use.
func Open(ctx context.Context, dbPath string) (Store, error) {
	// Ensure parent directory exists.
	dir := filepath.Dir(dbPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("creating database directory %s: %w", dir, err)
	}

	// Embed busy_timeout and WAL mode in the DSN so they apply to every
	// connection opened by the pool, not just the first one.
	dsn := dbPath + "?_busy_timeout=10000&_journal_mode=WAL&_foreign_keys=on"
	if dbPath == ":memory:" {
		dsn = dbPath
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("opening database: %w", err)
	}

	// SQLite only supports one writer at a time. Using a single connection
	// eliminates pool-level contention and makes the busy_timeout in the DSN
	// sufficient for all concurrent callers.
	db.SetMaxOpenConns(1)

	// Apply pragmas for in-memory databases (DSN params don't work there).
	if dbPath == ":memory:" {
		pragmas := []string{
			"PRAGMA journal_mode=WAL",
			"PRAGMA foreign_keys=ON",
			"PRAGMA busy_timeout=10000",
		}
		for _, p := range pragmas {
			if _, err := db.ExecContext(ctx, p); err != nil {
				_ = db.Close()
				return nil, fmt.Errorf("setting %s: %w", p, err)
			}
		}
	}

	if err := Migrate(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("running migrations: %w", err)
	}

	return &sqliteStore{db: db}, nil
}

func (s *sqliteStore) Close() error {
	return s.db.Close()
}

// ---------------------------------------------------------------------------
// Events
// ---------------------------------------------------------------------------

func (s *sqliteStore) InsertEvent(ctx context.Context, e *Event) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO events (feed_slug, event_key, event_title, summary, first_seen, last_updated, latest_link)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		e.FeedSlug, e.EventKey, e.EventTitle, e.Summary, e.FirstSeen, e.LastUpdated, e.LatestLink,
	)
	if err != nil {
		return 0, fmt.Errorf("inserting event: %w", err)
	}
	return res.LastInsertId()
}

func (s *sqliteStore) UpdateEventSummary(ctx context.Context, id int64, summary, latestLink, eventTitle string, lastUpdated time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE events SET summary = ?, latest_link = ?, event_title = ?, last_updated = ?
		WHERE id = ?`,
		summary, latestLink, eventTitle, lastUpdated, id,
	)
	if err != nil {
		return fmt.Errorf("updating event %d: %w", id, err)
	}
	return nil
}

func (s *sqliteStore) EventByKey(ctx context.Context, feedSlug, eventKey string) (*Event, error) {
	var e Event
	err := s.db.QueryRowContext(ctx, `
		SELECT id, feed_slug, event_key, event_title, summary, first_seen, last_updated, latest_link
		FROM events WHERE feed_slug = ? AND event_key = ?`,
		feedSlug, eventKey,
	).Scan(&e.ID, &e.FeedSlug, &e.EventKey, &e.EventTitle, &e.Summary, &e.FirstSeen, &e.LastUpdated, &e.LatestLink)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("querying event by key: %w", err)
	}
	return &e, nil
}

func (s *sqliteStore) RecentEventKeys(ctx context.Context, feedSlug string, limit int) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT event_key FROM events
		WHERE feed_slug = ?
		ORDER BY last_updated DESC
		LIMIT ?`,
		feedSlug, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("querying recent event keys: %w", err)
	}
	defer rows.Close()

	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("scanning event key: %w", err)
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func (s *sqliteStore) EventsForFeed(ctx context.Context, feedSlug string, limit int) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, feed_slug, event_key, event_title, summary, first_seen, last_updated, latest_link
		FROM events
		WHERE feed_slug = ?
		ORDER BY last_updated DESC
		LIMIT ?`,
		feedSlug, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("querying events for feed: %w", err)
	}
	defer rows.Close()

	var events []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.FeedSlug, &e.EventKey, &e.EventTitle, &e.Summary, &e.FirstSeen, &e.LastUpdated, &e.LatestLink); err != nil {
			return nil, fmt.Errorf("scanning event: %w", err)
		}
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Fetch tags for each event.
	for i := range events {
		tags, err := s.TagsForEvent(ctx, events[i].ID)
		if err != nil {
			return nil, fmt.Errorf("fetching tags for event %d: %w", events[i].ID, err)
		}
		for _, t := range tags {
			events[i].Tags = append(events[i].Tags, t.Name)
		}
	}

	return events, nil
}

// ---------------------------------------------------------------------------
// Articles
// ---------------------------------------------------------------------------

func (s *sqliteStore) InsertArticle(ctx context.Context, a *Article) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO articles (feed_slug, guid, original_title, original_link, published_at, full_text, status)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		a.FeedSlug, a.GUID, a.OriginalTitle, a.OriginalLink, a.PublishedAt, a.FullText, a.Status,
	)
	if err != nil {
		return 0, fmt.Errorf("inserting article: %w", err)
	}
	return res.LastInsertId()
}

func (s *sqliteStore) ArticleExists(ctx context.Context, feedSlug, guid string) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM articles WHERE feed_slug = ? AND guid = ?`,
		feedSlug, guid,
	).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("checking article existence: %w", err)
	}
	return count > 0, nil
}

func (s *sqliteStore) UpdateArticleStatus(ctx context.Context, id int64, status string, errorMessage *string, eventID *int64, isNewInfo bool) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE articles SET status = ?, error_message = ?, event_id = ?, is_new_info = ?
		WHERE id = ?`,
		status, errorMessage, eventID, isNewInfo, id,
	)
	if err != nil {
		return fmt.Errorf("updating article %d status: %w", id, err)
	}
	return nil
}

func (s *sqliteStore) UpdateArticleFullText(ctx context.Context, id int64, fullText string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE articles SET full_text = ? WHERE id = ?`,
		fullText, id,
	)
	if err != nil {
		return fmt.Errorf("updating article %d full text: %w", id, err)
	}
	return nil
}

func (s *sqliteStore) PendingArticles(ctx context.Context, feedSlug string) ([]Article, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, feed_slug, guid, original_title, original_link, published_at, fetched_at,
		       full_text, event_id, is_new_info, status, error_message
		FROM articles
		WHERE feed_slug = ? AND status = 'pending'
		ORDER BY fetched_at ASC`,
		feedSlug,
	)
	if err != nil {
		return nil, fmt.Errorf("querying pending articles: %w", err)
	}
	defer rows.Close()

	var articles []Article
	for rows.Next() {
		var a Article
		if err := rows.Scan(
			&a.ID, &a.FeedSlug, &a.GUID, &a.OriginalTitle, &a.OriginalLink,
			&a.PublishedAt, &a.FetchedAt, &a.FullText, &a.EventID,
			&a.IsNewInfo, &a.Status, &a.ErrorMessage,
		); err != nil {
			return nil, fmt.Errorf("scanning article: %w", err)
		}
		articles = append(articles, a)
	}
	return articles, rows.Err()
}

func (s *sqliteStore) ResetErrorArticles(ctx context.Context, feedSlug string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE articles SET status = 'pending', error_message = NULL
		WHERE feed_slug = ? AND status = 'error'`,
		feedSlug,
	)
	if err != nil {
		return 0, fmt.Errorf("resetting error articles for %s: %w", feedSlug, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("rows affected after reset: %w", err)
	}
	return n, nil
}

// ---------------------------------------------------------------------------
// Tags
// ---------------------------------------------------------------------------

func (s *sqliteStore) UpsertTag(ctx context.Context, name string) (int64, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return 0, fmt.Errorf("tag name must not be empty")
	}

	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO tags (name) VALUES (?)`, name)
	if err != nil {
		return 0, fmt.Errorf("upserting tag %q: %w", name, err)
	}

	var id int64
	err = s.db.QueryRowContext(ctx, `SELECT id FROM tags WHERE name = ?`, name).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("retrieving tag %q id: %w", name, err)
	}
	return id, nil
}

func (s *sqliteStore) AllTags(ctx context.Context) ([]Tag, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name FROM tags ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("querying tags: %w", err)
	}
	defer rows.Close()

	var tags []Tag
	for rows.Next() {
		var t Tag
		if err := rows.Scan(&t.ID, &t.Name); err != nil {
			return nil, fmt.Errorf("scanning tag: %w", err)
		}
		tags = append(tags, t)
	}
	return tags, rows.Err()
}

func (s *sqliteStore) LinkArticleTags(ctx context.Context, articleID int64, tagIDs []int64) error {
	if len(tagIDs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning article tag link tx: %w", err)
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO article_tags (article_id, tag_id) VALUES (?, ?)`)
	if err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("preparing article tag insert: %w", err)
	}
	defer stmt.Close()

	for _, tagID := range tagIDs {
		if _, err := stmt.ExecContext(ctx, articleID, tagID); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("linking article %d to tag %d: %w", articleID, tagID, err)
		}
	}
	return tx.Commit()
}

func (s *sqliteStore) LinkEventTags(ctx context.Context, eventID int64, tagIDs []int64) error {
	if len(tagIDs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning event tag link tx: %w", err)
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO event_tags (event_id, tag_id) VALUES (?, ?)`)
	if err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("preparing event tag insert: %w", err)
	}
	defer stmt.Close()

	for _, tagID := range tagIDs {
		if _, err := stmt.ExecContext(ctx, eventID, tagID); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("linking event %d to tag %d: %w", eventID, tagID, err)
		}
	}
	return tx.Commit()
}

func (s *sqliteStore) TagsForEvent(ctx context.Context, eventID int64) ([]Tag, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.id, t.name
		FROM tags t
		JOIN event_tags et ON et.tag_id = t.id
		WHERE et.event_id = ?
		ORDER BY t.name`,
		eventID,
	)
	if err != nil {
		return nil, fmt.Errorf("querying tags for event %d: %w", eventID, err)
	}
	defer rows.Close()

	var tags []Tag
	for rows.Next() {
		var t Tag
		if err := rows.Scan(&t.ID, &t.Name); err != nil {
			return nil, fmt.Errorf("scanning tag: %w", err)
		}
		tags = append(tags, t)
	}
	return tags, rows.Err()
}
