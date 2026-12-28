package feeds

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/scubadam/human-tracks/internal/normalize"
)

const (
	lookupArtistSQL = `
SELECT feed, name, channel_id, handle, score, signals_json
FROM feed_entries
WHERE artist_key = ? AND artist_key != '' AND score >= ?
ORDER BY score DESC, id DESC
LIMIT 1`

	lookupChannelSQL = `
SELECT feed, name, channel_id, handle, score, signals_json
FROM (
	SELECT * FROM (
		SELECT id, feed, name, channel_id, handle, score, signals_json
		FROM feed_entries
		WHERE channel_key = ? AND channel_key != '' AND score >= ?
		ORDER BY score DESC, id DESC
		LIMIT 1
	)
	UNION ALL
	SELECT * FROM (
		SELECT id, feed, name, channel_id, handle, score, signals_json
		FROM feed_entries
		WHERE handle_key = ? AND handle_key != '' AND score >= ?
		ORDER BY score DESC, id DESC
		LIMIT 1
	)
)
ORDER BY score DESC, id DESC
LIMIT 1`

	countArtistsSQL = `SELECT COUNT(DISTINCT artist_key) FROM feed_entries WHERE artist_key != ''`
	countChannelsSQL = `
SELECT COUNT(*) FROM (
	SELECT channel_key AS k FROM feed_entries WHERE channel_key != ''
	UNION
	SELECT handle_key AS k FROM feed_entries WHERE handle_key != ''
)`
)

// EnsureSQLiteSchema creates the feed tables and partial composite indexes if they do not exist.
func EnsureSQLiteSchema(db *sql.DB) error {
	const schema = `
CREATE TABLE IF NOT EXISTS feed_statuses (
	name TEXT PRIMARY KEY,
	url TEXT NOT NULL,
	format TEXT NOT NULL,
	enabled INTEGER NOT NULL,
	entry_count INTEGER NOT NULL,
	last_sync_unix_nano INTEGER NOT NULL,
	last_error TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS feed_entries (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	feed TEXT NOT NULL,
	artist_key TEXT NOT NULL,
	channel_key TEXT NOT NULL,
	handle_key TEXT NOT NULL,
	name TEXT NOT NULL,
	channel_id TEXT NOT NULL,
	handle TEXT NOT NULL,
	score INTEGER NOT NULL,
	signals_json TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_feed_entries_feed
	ON feed_entries(feed);
CREATE INDEX IF NOT EXISTS idx_feed_entries_artist
	ON feed_entries(artist_key, score DESC, id DESC)
	WHERE artist_key != '';
CREATE INDEX IF NOT EXISTS idx_feed_entries_channel
	ON feed_entries(channel_key, score DESC, id DESC)
	WHERE channel_key != '';
CREATE INDEX IF NOT EXISTS idx_feed_entries_handle
	ON feed_entries(handle_key, score DESC, id DESC)
	WHERE handle_key != '';`
	if _, err := db.Exec(schema); err != nil {
		return fmt.Errorf("create feed sqlite schema: %w", err)
	}
	return nil
}

// AttachDB switches the index to SQLite-backed storage and clears in-memory entry maps.
func (idx *Index) AttachDB(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("sqlite db must not be nil")
	}
	if err := EnsureSQLiteSchema(db); err != nil {
		return err
	}

	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin attach db tx: %w", err)
	}
	for _, s := range idx.sources {
		enabledInt := 0
		if s.Enabled {
			enabledInt = 1
		}
		if !s.Enabled {
			if _, err := tx.Exec(`DELETE FROM feed_entries WHERE feed = ?`, s.Name); err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("prune disabled feed %q: %w", s.Name, err)
			}
			if _, err := tx.Exec(`
INSERT INTO feed_statuses (name, url, format, enabled, entry_count, last_sync_unix_nano, last_error)
VALUES (?, ?, ?, 0, 0, 0, '')
ON CONFLICT(name) DO UPDATE SET
	url = excluded.url,
	format = excluded.format,
	enabled = 0,
	entry_count = 0`, s.Name, s.URL, s.Format); err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("update disabled feed status %q: %w", s.Name, err)
			}
		} else {
			if _, err := tx.Exec(`
INSERT INTO feed_statuses (name, url, format, enabled, entry_count, last_sync_unix_nano, last_error)
VALUES (?, ?, ?, ?, 0, 0, '')
ON CONFLICT(name) DO UPDATE SET
	url = excluded.url,
	format = excluded.format,
	enabled = excluded.enabled`, s.Name, s.URL, s.Format, enabledInt); err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("upsert feed status %q: %w", s.Name, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit attach db tx: %w", err)
	}

	statuses, err := loadStatusesDB(db)
	if err != nil {
		return err
	}
	artists, channels, err := countTotalsDB(db)
	if err != nil {
		return err
	}

	idx.mu.Lock()
	defer idx.mu.Unlock()
	idx.db = db
	idx.perFeed = nil
	idx.byArtist = nil
	idx.byChannel = nil
	idx.dbArtists = artists
	idx.dbChannels = channels

	if len(idx.sources) == 0 {
		idx.statuses = statuses
		return nil
	}
	nextStatuses := make(map[string]FeedStatus, len(idx.sources))
	for _, s := range idx.sources {
		if st, ok := statuses[s.Name]; ok {
			st.URL = s.URL
			st.Format = s.Format
			st.Enabled = s.Enabled
			nextStatuses[s.Name] = st
		} else {
			nextStatuses[s.Name] = FeedStatus{
				Name:    s.Name,
				URL:     s.URL,
				Format:  s.Format,
				Enabled: s.Enabled,
			}
		}
	}
	idx.statuses = nextStatuses
	return nil
}

func (idx *Index) replaceFeedDB(db *sql.DB, feedName string, entries []Entry, syncedAt time.Time) error {
	idx.mu.RLock()
	meta := idx.statuses[feedName]
	idx.mu.RUnlock()

	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin replace feed %q tx: %w", feedName, err)
	}
	if _, err := tx.Exec(`DELETE FROM feed_entries WHERE feed = ?`, feedName); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("delete old entries for feed %q: %w", feedName, err)
	}

	stmt, err := tx.Prepare(`
INSERT INTO feed_entries (feed, artist_key, channel_key, handle_key, name, channel_id, handle, score, signals_json)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("prepare insert for feed %q: %w", feedName, err)
	}
	for _, e := range entries {
		ak := normalize.ArtistKey(e.Name)
		ck := normalize.ChannelKey(e.ChannelID)
		hk := normalize.ChannelKey(e.Handle)
		if ak == "" && ck == "" && hk == "" {
			continue
		}
		sigJSON := "[]"
		if len(e.Signals) > 0 {
			if b, err := json.Marshal(e.Signals); err == nil {
				sigJSON = string(b)
			}
		}
		if _, err := stmt.Exec(feedName, ak, ck, hk, e.Name, e.ChannelID, e.Handle, e.Score, sigJSON); err != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
			return fmt.Errorf("insert entry for feed %q: %w", feedName, err)
		}
	}
	if err := stmt.Close(); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("close insert stmt for feed %q: %w", feedName, err)
	}

	enabledInt := 0
	if meta.Enabled {
		enabledInt = 1
	}
	syncNano := syncedAt.UTC().UnixNano()
	if _, err := tx.Exec(`
INSERT INTO feed_statuses (name, url, format, enabled, entry_count, last_sync_unix_nano, last_error)
VALUES (?, ?, ?, ?, ?, ?, '')
ON CONFLICT(name) DO UPDATE SET
	entry_count = excluded.entry_count,
	last_sync_unix_nano = excluded.last_sync_unix_nano,
	last_error = ''`, feedName, meta.URL, meta.Format, enabledInt, len(entries), syncNano); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("upsert status for feed %q: %w", feedName, err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit replace feed %q tx: %w", feedName, err)
	}

	artists, channels, err := countTotalsDB(db)
	if err != nil {
		return err
	}

	idx.mu.Lock()
	st := idx.statuses[feedName]
	st.Name = feedName
	st.EntryCount = len(entries)
	st.LastSync = syncedAt.UTC()
	st.LastError = ""
	idx.statuses[feedName] = st
	idx.dbArtists = artists
	idx.dbChannels = channels
	idx.mu.Unlock()
	return nil
}

func (idx *Index) persistFeedErrorDB(db *sql.DB, feedName string, meta FeedStatus, errMsg string) error {
	enabledInt := 0
	if meta.Enabled {
		enabledInt = 1
	}
	var syncNano int64
	if !meta.LastSync.IsZero() {
		syncNano = meta.LastSync.UTC().UnixNano()
	}
	_, err := db.Exec(`
INSERT INTO feed_statuses (name, url, format, enabled, entry_count, last_sync_unix_nano, last_error)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(name) DO UPDATE SET
	last_error = excluded.last_error`, feedName, meta.URL, meta.Format, enabledInt, meta.EntryCount, syncNano, errMsg)
	return err
}

func lookupArtistDB(db *sql.DB, key string, minScore int) (Entry, bool) {
	return scanEntryRow(db.QueryRow(lookupArtistSQL, key, minScore))
}

func lookupChannelDB(db *sql.DB, key string, minScore int) (Entry, bool) {
	return scanEntryRow(db.QueryRow(lookupChannelSQL, key, minScore, key, minScore))
}

func scanEntryRow(row *sql.Row) (Entry, bool) {
	var e Entry
	var sigJSON string
	err := row.Scan(&e.Feed, &e.Name, &e.ChannelID, &e.Handle, &e.Score, &sigJSON)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return Entry{}, false
		}
		return Entry{}, false
	}
	if sigJSON != "" && sigJSON != "[]" {
		_ = json.Unmarshal([]byte(sigJSON), &e.Signals)
	}
	return e, true
}

func loadStatusesDB(db *sql.DB) (map[string]FeedStatus, error) {
	rows, err := db.Query(`SELECT name, url, format, enabled, entry_count, last_sync_unix_nano, last_error FROM feed_statuses`)
	if err != nil {
		return nil, fmt.Errorf("query feed_statuses: %w", err)
	}
	defer rows.Close()

	out := make(map[string]FeedStatus)
	for rows.Next() {
		var st FeedStatus
		var enabledInt int
		var syncNano int64
		if err := rows.Scan(&st.Name, &st.URL, &st.Format, &enabledInt, &st.EntryCount, &syncNano, &st.LastError); err != nil {
			return nil, fmt.Errorf("scan feed_statuses: %w", err)
		}
		st.Enabled = enabledInt != 0
		if syncNano > 0 {
			st.LastSync = time.Unix(0, syncNano).UTC()
		}
		out[st.Name] = st
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate feed_statuses: %w", err)
	}
	return out, nil
}

func countTotalsDB(db *sql.DB) (artists, channels int, err error) {
	if err := db.QueryRow(countArtistsSQL).Scan(&artists); err != nil {
		return 0, 0, fmt.Errorf("count distinct feed artists: %w", err)
	}
	if err := db.QueryRow(countChannelsSQL).Scan(&channels); err != nil {
		return 0, 0, fmt.Errorf("count distinct feed channels: %w", err)
	}
	return artists, channels, nil
}
