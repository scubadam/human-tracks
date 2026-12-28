package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/scubadam/human-tracks/internal/config"
	"github.com/scubadam/human-tracks/internal/feeds"
	"github.com/scubadam/human-tracks/internal/normalize"
)

const (
	maxListEntries    = 1000
	maxListValueBytes = 512

	sqliteFilename      = "human-tracks.db"
	legacyStateFilename = "state.json"
	kvPolicyKey         = "policy"
	kvListsKey          = "lists"
	kvMigratedStateKey  = "migrated_state_json"
)

type CachedVerdict struct {
	Verdict     string    `json:"verdict"`
	Action      string    `json:"action"`
	MatchedRule string    `json:"matched_rule"`
	Reasons     []string  `json:"reasons"`
	ArtistKey   string    `json:"artist_key,omitempty"`
	ChannelKey  string    `json:"channel_key,omitempty"`
	CachedAt    time.Time `json:"cached_at"`
}

type HistoryEntry struct {
	Timestamp   time.Time `json:"timestamp"`
	Source      string    `json:"source,omitempty"`
	DeviceName  string    `json:"device_name,omitempty"`
	Artist      string    `json:"artist"`
	Title       string    `json:"title,omitempty"`
	ChannelID   string    `json:"channel_id,omitempty"`
	Verdict     string    `json:"verdict"`
	Action      string    `json:"action"`
	MatchedRule string    `json:"matched_rule"`
	Reasons     []string  `json:"reasons"`
	Skipped     bool      `json:"skipped"`
}

type PersistedState struct {
	Policy       config.PolicyConfig      `json:"policy"`
	Lists        config.ListsConfig       `json:"lists"`
	Cache        map[string]CachedVerdict `json:"cache"`
	History      []HistoryEntry           `json:"history"`
	FeedSnapshot *feeds.Snapshot          `json:"feed_snapshot,omitempty"`
}

type Store struct {
	mu                sync.RWMutex
	db                *sql.DB
	dbPath            string
	keepHistory       bool
	maxHistoryEntries int
	cacheTTL          time.Duration
	policy            config.PolicyConfig
	lists             config.ListsConfig
}

func Open(dataDir string, initial config.Config) (*Store, error) {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = "./data"
	}
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, fmt.Errorf("create data dir %q: %w", dataDir, err)
	}
	dbPath := filepath.Join(dataDir, sqliteFilename)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := configureSQLite(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := ensureStoreSchema(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := feeds.EnsureSQLiteSchema(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	_ = os.Chmod(dbPath, 0o600)

	s := &Store{
		db:                db,
		dbPath:            dbPath,
		keepHistory:       initial.Privacy.KeepHistory,
		maxHistoryEntries: initial.Privacy.MaxHistoryEntries,
		cacheTTL:          time.Duration(initial.Privacy.CacheTTLHours) * time.Hour,
		policy:            clonePolicy(initial.Policy),
		lists:             cloneLists(initial.Lists),
	}

	if err := s.migrateLegacyStateIfNeeded(filepath.Join(dataDir, legacyStateFilename), initial); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.loadCoreState(initial); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) DB() *sql.DB {
	return s.db
}

func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

func configureSQLite(db *sql.DB) error {
	pragmas := []string{
		`PRAGMA journal_mode = WAL`,
		`PRAGMA synchronous = NORMAL`,
		`PRAGMA busy_timeout = 5000`,
		`PRAGMA temp_store = MEMORY`,
		`PRAGMA cache_size = -4000`,
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			return fmt.Errorf("apply sqlite pragma %q: %w", p, err)
		}
	}
	return nil
}

func ensureStoreSchema(db *sql.DB) error {
	const schema = `
CREATE TABLE IF NOT EXISTS kv_state (
	key TEXT PRIMARY KEY,
	value_json TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS verdict_cache (
	cache_key TEXT PRIMARY KEY,
	artist_key TEXT NOT NULL,
	channel_key TEXT NOT NULL,
	verdict TEXT NOT NULL,
	action TEXT NOT NULL,
	matched_rule TEXT NOT NULL,
	reasons_json TEXT NOT NULL,
	cached_at_unix_nano INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_verdict_cache_artist
	ON verdict_cache(artist_key)
	WHERE artist_key != '';
CREATE INDEX IF NOT EXISTS idx_verdict_cache_channel
	ON verdict_cache(channel_key)
	WHERE channel_key != '';
CREATE INDEX IF NOT EXISTS idx_verdict_cache_ts
	ON verdict_cache(cached_at_unix_nano);
CREATE TABLE IF NOT EXISTS history (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_unix_nano INTEGER NOT NULL,
	entry_json TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT PRIMARY KEY,
	subject TEXT NOT NULL,
	username TEXT NOT NULL,
	email TEXT NOT NULL,
	created_at_unix_nano INTEGER NOT NULL,
	expires_at_unix_nano INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_expires
	ON sessions(expires_at_unix_nano);
CREATE TABLE IF NOT EXISTS api_keys (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	prefix TEXT NOT NULL,
	key_hash TEXT NOT NULL UNIQUE,
	created_by TEXT NOT NULL,
	created_at_unix_nano INTEGER NOT NULL,
	last_used_unix_nano INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_api_keys_hash
	ON api_keys(key_hash);`
	if _, err := db.Exec(schema); err != nil {
		return fmt.Errorf("create store sqlite schema: %w", err)
	}
	return nil
}

func (s *Store) migrateLegacyStateIfNeeded(legacyPath string, initial config.Config) error {
	var marker string
	err := s.db.QueryRow(`SELECT value_json FROM kv_state WHERE key = ?`, kvMigratedStateKey).Scan(&marker)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("check legacy state migration marker: %w", err)
	}

	raw, err := os.ReadFile(legacyPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read legacy state %q: %w", legacyPath, err)
	}

	var loaded PersistedState
	if err := json.Unmarshal(raw, &loaded); err != nil {
		return fmt.Errorf("parse legacy state %q: %w", legacyPath, err)
	}

	pol := initial.Policy
	if loaded.Policy.Mode != "" {
		if err := loaded.Policy.Validate(); err == nil {
			pol = loaded.Policy
		}
	}
	lists := mergeLists(initial.Lists, loaded.Lists)

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin legacy migration tx: %w", err)
	}
	if err := upsertKVTx(tx, kvPolicyKey, pol); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := upsertKVTx(tx, kvListsKey, lists); err != nil {
		_ = tx.Rollback()
		return err
	}

	now := time.Now().UTC()
	cacheStmt, err := tx.Prepare(`
INSERT OR REPLACE INTO verdict_cache
	(cache_key, artist_key, channel_key, verdict, action, matched_rule, reasons_json, cached_at_unix_nano)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	for k, cv := range loaded.Cache {
		if k == "" || (!cv.CachedAt.IsZero() && now.Sub(cv.CachedAt) > s.cacheTTL) {
			continue
		}
		cachedAt := cv.CachedAt
		if cachedAt.IsZero() {
			cachedAt = now
		}
		reasonsJSON := encodeReasons(cv.Reasons)
		if _, err := cacheStmt.Exec(k, cv.ArtistKey, cv.ChannelKey, cv.Verdict, cv.Action, cv.MatchedRule, reasonsJSON, cachedAt.UTC().UnixNano()); err != nil {
			_ = cacheStmt.Close()
			_ = tx.Rollback()
			return fmt.Errorf("migrate cache entry %q: %w", k, err)
		}
	}
	_ = cacheStmt.Close()

	// Legacy History stores newest first; insert oldest first so ORDER BY id DESC matches.
	if len(loaded.History) > 0 {
		limit := len(loaded.History)
		if s.maxHistoryEntries > 0 && limit > s.maxHistoryEntries {
			limit = s.maxHistoryEntries
		}
		histStmt, err := tx.Prepare(`INSERT INTO history (ts_unix_nano, entry_json) VALUES (?, ?)`)
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		for i := limit - 1; i >= 0; i-- {
			entry := loaded.History[i]
			if entry.Timestamp.IsZero() {
				entry.Timestamp = now
			}
			b, err := json.Marshal(entry)
			if err != nil {
				_ = histStmt.Close()
				_ = tx.Rollback()
				return fmt.Errorf("marshal migrated history entry: %w", err)
			}
			if _, err := histStmt.Exec(entry.Timestamp.UTC().UnixNano(), string(b)); err != nil {
				_ = histStmt.Close()
				_ = tx.Rollback()
				return fmt.Errorf("migrate history entry: %w", err)
			}
		}
		_ = histStmt.Close()
	}

	if loaded.FeedSnapshot != nil {
		if err := migrateFeedSnapshotTx(tx, *loaded.FeedSnapshot); err != nil {
			_ = tx.Rollback()
			return err
		}
	}

	if _, err := tx.Exec(`
INSERT INTO kv_state (key, value_json) VALUES (?, '1')
ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json`, kvMigratedStateKey); err != nil {
		_ = tx.Rollback()
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit legacy migration tx: %w", err)
	}

	migratedPath := legacyPath + ".migrated"
	if err := os.Rename(legacyPath, migratedPath); err != nil {
		slog.Warn("failed to rename migrated state.json", "from", legacyPath, "to", migratedPath, "err", err)
	} else {
		slog.Info("migrated legacy state.json to sqlite", "db", s.dbPath, "backup", migratedPath)
	}
	return nil
}

func migrateFeedSnapshotTx(tx *sql.Tx, snap feeds.Snapshot) error {
	feedStmt, err := tx.Prepare(`
INSERT INTO feed_entries (feed, artist_key, channel_key, handle_key, name, channel_id, handle, score, signals_json)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(snap.ByArtist)+len(snap.ByChannel))
	insertUnique := func(e feeds.Entry) error {
		sig := e.Feed + "|" + e.Name + "|" + e.ChannelID + "|" + e.Handle
		if _, ok := seen[sig]; ok {
			return nil
		}
		seen[sig] = struct{}{}
		ak := normalize.ArtistKey(e.Name)
		ck := normalize.ChannelKey(e.ChannelID)
		hk := normalize.ChannelKey(e.Handle)
		if ak == "" && ck == "" && hk == "" {
			return nil
		}
		sigJSON := "[]"
		if len(e.Signals) > 0 {
			if b, err := json.Marshal(e.Signals); err == nil {
				sigJSON = string(b)
			}
		}
		_, err := feedStmt.Exec(e.Feed, ak, ck, hk, e.Name, e.ChannelID, e.Handle, e.Score, sigJSON)
		return err
	}
	for _, e := range snap.ByArtist {
		if err := insertUnique(e); err != nil {
			_ = feedStmt.Close()
			return fmt.Errorf("migrate feed artist entry: %w", err)
		}
	}
	for _, e := range snap.ByChannel {
		if err := insertUnique(e); err != nil {
			_ = feedStmt.Close()
			return fmt.Errorf("migrate feed channel entry: %w", err)
		}
	}
	_ = feedStmt.Close()

	for _, st := range snap.Statuses {
		enabledInt := 0
		if st.Enabled {
			enabledInt = 1
		}
		var syncNano int64
		if !st.LastSync.IsZero() {
			syncNano = st.LastSync.UTC().UnixNano()
		}
		if _, err := tx.Exec(`
INSERT INTO feed_statuses (name, url, format, enabled, entry_count, last_sync_unix_nano, last_error)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(name) DO UPDATE SET
	url = excluded.url,
	format = excluded.format,
	enabled = excluded.enabled,
	entry_count = excluded.entry_count,
	last_sync_unix_nano = excluded.last_sync_unix_nano,
	last_error = excluded.last_error`,
			st.Name, st.URL, st.Format, enabledInt, st.EntryCount, syncNano, st.LastError); err != nil {
			return fmt.Errorf("migrate feed status %q: %w", st.Name, err)
		}
	}
	return nil
}

func (s *Store) loadCoreState(initial config.Config) error {
	var polJSON string
	err := s.db.QueryRow(`SELECT value_json FROM kv_state WHERE key = ?`, kvPolicyKey).Scan(&polJSON)
	if err == nil {
		var loaded config.PolicyConfig
		if err := json.Unmarshal([]byte(polJSON), &loaded); err == nil && loaded.Mode != "" && loaded.Validate() == nil {
			s.policy = clonePolicy(loaded)
		} else {
			if err := s.saveKV(kvPolicyKey, s.policy); err != nil {
				return err
			}
		}
	} else if errors.Is(err, sql.ErrNoRows) {
		if err := s.saveKV(kvPolicyKey, s.policy); err != nil {
			return err
		}
	} else {
		return fmt.Errorf("load policy from sqlite: %w", err)
	}

	var listsJSON string
	err = s.db.QueryRow(`SELECT value_json FROM kv_state WHERE key = ?`, kvListsKey).Scan(&listsJSON)
	if err == nil {
		var saved config.ListsConfig
		if err := json.Unmarshal([]byte(listsJSON), &saved); err != nil {
			return fmt.Errorf("parse lists from sqlite: %w", err)
		}
		s.lists = mergeLists(initial.Lists, saved)
		if err := s.saveKV(kvListsKey, s.lists); err != nil {
			return err
		}
	} else if errors.Is(err, sql.ErrNoRows) {
		if err := s.saveKV(kvListsKey, s.lists); err != nil {
			return err
		}
	} else {
		return fmt.Errorf("load lists from sqlite: %w", err)
	}
	return nil
}

func (s *Store) saveKV(key string, val any) error {
	b, err := json.Marshal(val)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`
INSERT INTO kv_state (key, value_json) VALUES (?, ?)
ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json`, key, string(b))
	return err
}

func upsertKVTx(tx *sql.Tx, key string, val any) error {
	b, err := json.Marshal(val)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`
INSERT INTO kv_state (key, value_json) VALUES (?, ?)
ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json`, key, string(b))
	return err
}

func (s *Store) Policy() config.PolicyConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clonePolicy(s.policy)
}

func (s *Store) SetPolicy(p config.PolicyConfig) error {
	if err := p.Validate(); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := upsertKVTx(tx, kvPolicyKey, p); err != nil {
		_ = tx.Rollback()
		return err
	}
	// Policy changes invalidate cached verdicts immediately.
	if _, err := tx.Exec(`DELETE FROM verdict_cache`); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.mu.Lock()
	s.policy = clonePolicy(p)
	s.mu.Unlock()
	return nil
}

func (s *Store) Lists() config.ListsConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneLists(s.lists)
}

func (s *Store) ModifyList(target string, add bool, kind string, value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return fmt.Errorf("value must not be empty")
	}
	if len(value) > maxListValueBytes {
		return fmt.Errorf("value exceeds max length (%d bytes)", maxListValueBytes)
	}
	if kind == "pattern" && add {
		if _, err := regexp.Compile(value); err != nil {
			return fmt.Errorf("invalid regex pattern: %w", err)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	next := cloneLists(s.lists)
	var slicePtr *[]string
	switch target + ":" + kind {
	case "allow:artist":
		slicePtr = &next.AllowArtists
	case "allow:channel_id":
		slicePtr = &next.AllowChannelIDs
	case "allow:pattern":
		slicePtr = &next.AllowPatterns
	case "block:artist":
		slicePtr = &next.BlockArtists
	case "block:channel_id":
		slicePtr = &next.BlockChannelIDs
	case "block:pattern":
		slicePtr = &next.BlockPatterns
	default:
		return fmt.Errorf("invalid list target/kind %q/%q", target, kind)
	}

	norm := value
	if kind == "artist" {
		norm = normalize.ArtistKey(value)
	} else if kind == "channel_id" {
		norm = normalize.ChannelKey(value)
	}
	if norm == "" {
		return fmt.Errorf("value normalizes to empty key")
	}

	if add {
		exists := false
		for _, item := range *slicePtr {
			if matchListItem(kind, item, norm) {
				exists = true
				break
			}
		}
		if !exists {
			if len(*slicePtr) >= maxListEntries {
				return fmt.Errorf("list exceeds max entries (%d)", maxListEntries)
			}
			*slicePtr = append(*slicePtr, value)
		}
	} else {
		filtered := make([]string, 0, len(*slicePtr))
		for _, item := range *slicePtr {
			if !matchListItem(kind, item, norm) {
				filtered = append(filtered, item)
			}
		}
		*slicePtr = filtered
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := upsertKVTx(tx, kvListsKey, next); err != nil {
		_ = tx.Rollback()
		return err
	}

	// Instant exact invalidation (full cache reset for regex patterns).
	switch kind {
	case "pattern":
		_, err = tx.Exec(`DELETE FROM verdict_cache`)
	case "artist":
		_, err = tx.Exec(`DELETE FROM verdict_cache WHERE cache_key = ? OR artist_key = ?`, norm, norm)
	case "channel_id":
		_, err = tx.Exec(`DELETE FROM verdict_cache WHERE cache_key = ? OR channel_key = ?`, norm, norm)
	}
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	s.lists = next
	return nil
}

func matchListItem(kind, existing, normTarget string) bool {
	switch kind {
	case "artist":
		return normalize.ArtistKey(existing) == normTarget
	case "channel_id":
		return normalize.ChannelKey(existing) == normTarget
	default:
		return strings.TrimSpace(existing) == normTarget
	}
}

func (s *Store) GetCached(key string) (CachedVerdict, bool) {
	if key == "" {
		return CachedVerdict{}, false
	}
	var cv CachedVerdict
	var reasonsJSON string
	var cachedAtNano int64
	err := s.db.QueryRow(`
SELECT verdict, action, matched_rule, reasons_json, artist_key, channel_key, cached_at_unix_nano
FROM verdict_cache
WHERE cache_key = ?`, key).Scan(&cv.Verdict, &cv.Action, &cv.MatchedRule, &reasonsJSON, &cv.ArtistKey, &cv.ChannelKey, &cachedAtNano)
	if err != nil {
		return CachedVerdict{}, false
	}
	cv.CachedAt = time.Unix(0, cachedAtNano).UTC()
	if time.Since(cv.CachedAt) > s.cacheTTL {
		return CachedVerdict{}, false
	}
	if reasonsJSON != "" && reasonsJSON != "[]" {
		_ = json.Unmarshal([]byte(reasonsJSON), &cv.Reasons)
	}
	return cv, true
}

func (s *Store) PutCached(key string, cv CachedVerdict) {
	if key == "" {
		return
	}
	now := time.Now().UTC()
	cv.CachedAt = now
	cutoff := now.Add(-s.cacheTTL).UnixNano()
	reasonsJSON := encodeReasons(cv.Reasons)

	tx, err := s.db.Begin()
	if err != nil {
		slog.Warn("failed to begin verdict cache tx", "err", err)
		return
	}
	if _, err := tx.Exec(`DELETE FROM verdict_cache WHERE cached_at_unix_nano < ?`, cutoff); err != nil {
		_ = tx.Rollback()
		slog.Warn("failed to prune expired verdict cache", "err", err)
		return
	}
	if _, err := tx.Exec(`
INSERT INTO verdict_cache
	(cache_key, artist_key, channel_key, verdict, action, matched_rule, reasons_json, cached_at_unix_nano)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(cache_key) DO UPDATE SET
	artist_key = excluded.artist_key,
	channel_key = excluded.channel_key,
	verdict = excluded.verdict,
	action = excluded.action,
	matched_rule = excluded.matched_rule,
	reasons_json = excluded.reasons_json,
	cached_at_unix_nano = excluded.cached_at_unix_nano`,
		key, cv.ArtistKey, cv.ChannelKey, cv.Verdict, cv.Action, cv.MatchedRule, reasonsJSON, now.UnixNano()); err != nil {
		_ = tx.Rollback()
		slog.Warn("failed to persist verdict cache", "err", err)
		return
	}
	if err := tx.Commit(); err != nil {
		slog.Warn("failed to commit verdict cache", "err", err)
	}
}

func (s *Store) CacheSize() int {
	cutoff := time.Now().UTC().Add(-s.cacheTTL).UnixNano()
	_, _ = s.db.Exec(`DELETE FROM verdict_cache WHERE cached_at_unix_nano < ?`, cutoff)
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM verdict_cache`).Scan(&count); err != nil {
		slog.Warn("failed to count verdict cache", "err", err)
		return 0
	}
	return count
}

func (s *Store) AppendHistory(entry HistoryEntry) {
	if !s.keepHistory || s.maxHistoryEntries <= 0 {
		return
	}
	if entry.Timestamp.IsZero() {
		entry.Timestamp = time.Now().UTC()
	}
	b, err := json.Marshal(entry)
	if err != nil {
		slog.Warn("failed to marshal history entry", "err", err)
		return
	}

	tx, err := s.db.Begin()
	if err != nil {
		slog.Warn("failed to begin history tx", "err", err)
		return
	}
	if _, err := tx.Exec(`INSERT INTO history (ts_unix_nano, entry_json) VALUES (?, ?)`, entry.Timestamp.UTC().UnixNano(), string(b)); err != nil {
		_ = tx.Rollback()
		slog.Warn("failed to insert history entry", "err", err)
		return
	}
	if _, err := tx.Exec(`DELETE FROM history WHERE id NOT IN (SELECT id FROM history ORDER BY id DESC LIMIT ?)`, s.maxHistoryEntries); err != nil {
		_ = tx.Rollback()
		slog.Warn("failed to trim history", "err", err)
		return
	}
	if err := tx.Commit(); err != nil {
		slog.Warn("failed to commit history tx", "err", err)
	}
}

func (s *Store) History(limit int) []HistoryEntry {
	if !s.keepHistory {
		return []HistoryEntry{}
	}
	q := `SELECT entry_json FROM history ORDER BY id DESC`
	var rows *sql.Rows
	var err error
	if limit > 0 {
		rows, err = s.db.Query(q+` LIMIT ?`, limit)
	} else {
		rows, err = s.db.Query(q)
	}
	if err != nil {
		slog.Warn("failed to query history", "err", err)
		return []HistoryEntry{}
	}
	defer rows.Close()

	out := []HistoryEntry{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			continue
		}
		var entry HistoryEntry
		if err := json.Unmarshal([]byte(raw), &entry); err != nil {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func (s *Store) ClearHistory() error {
	_, err := s.db.Exec(`DELETE FROM history`)
	return err
}

func encodeReasons(reasons []string) string {
	if len(reasons) == 0 {
		return "[]"
	}
	b, err := json.Marshal(reasons)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func clonePolicy(p config.PolicyConfig) config.PolicyConfig {
	p.DisclosurePatterns = append([]string(nil), p.DisclosurePatterns...)
	return p
}

func cloneLists(in config.ListsConfig) config.ListsConfig {
	cp := func(s []string) []string {
		out := make([]string, len(s))
		copy(out, s)
		return out
	}
	return config.ListsConfig{
		AllowArtists:    cp(in.AllowArtists),
		AllowChannelIDs: cp(in.AllowChannelIDs),
		AllowPatterns:   cp(in.AllowPatterns),
		BlockArtists:    cp(in.BlockArtists),
		BlockChannelIDs: cp(in.BlockChannelIDs),
		BlockPatterns:   cp(in.BlockPatterns),
	}
}

func mergeLists(base, saved config.ListsConfig) config.ListsConfig {
	merge := func(a, b []string, kind string) []string {
		seen := make(map[string]struct{})
		out := make([]string, 0, len(a)+len(b))
		add := func(s string) {
			s = strings.TrimSpace(s)
			if s == "" {
				return
			}
			key := s
			if kind == "artist" {
				key = normalize.ArtistKey(s)
			} else if kind == "channel_id" {
				key = normalize.ChannelKey(s)
			}
			if _, ok := seen[key]; ok {
				return
			}
			seen[key] = struct{}{}
			out = append(out, s)
		}
		for _, v := range a {
			add(v)
		}
		for _, v := range b {
			add(v)
		}
		return out
	}
	return config.ListsConfig{
		AllowArtists:    merge(base.AllowArtists, saved.AllowArtists, "artist"),
		AllowChannelIDs: merge(base.AllowChannelIDs, saved.AllowChannelIDs, "channel_id"),
		AllowPatterns:   merge(base.AllowPatterns, saved.AllowPatterns, "pattern"),
		BlockArtists:    merge(base.BlockArtists, saved.BlockArtists, "artist"),
		BlockChannelIDs: merge(base.BlockChannelIDs, saved.BlockChannelIDs, "channel_id"),
		BlockPatterns:   merge(base.BlockPatterns, saved.BlockPatterns, "pattern"),
	}
}
