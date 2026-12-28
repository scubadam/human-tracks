package store

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/scubadam/human-tracks/internal/config"
	"github.com/scubadam/human-tracks/internal/feeds"
	"github.com/scubadam/human-tracks/internal/normalize"
)

const (
	maxListEntries    = 1000
	maxListValueBytes = 512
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
	path              string
	keepHistory       bool
	maxHistoryEntries int
	cacheTTL          time.Duration
	state             PersistedState
}

func Open(dataDir string, initial config.Config) (*Store, error) {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = "./data"
	}
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, fmt.Errorf("create data dir %q: %w", dataDir, err)
	}
	path := filepath.Join(dataDir, "state.json")
	s := &Store{
		path:              path,
		keepHistory:       initial.Privacy.KeepHistory,
		maxHistoryEntries: initial.Privacy.MaxHistoryEntries,
		cacheTTL:          time.Duration(initial.Privacy.CacheTTLHours) * time.Hour,
		state: PersistedState{
			Policy:  initial.Policy,
			Lists:   cloneLists(initial.Lists),
			Cache:   make(map[string]CachedVerdict),
			History: []HistoryEntry{},
		},
	}

	raw, err := os.ReadFile(path)
	if err == nil {
		var loaded PersistedState
		if err := json.Unmarshal(raw, &loaded); err != nil {
			return nil, fmt.Errorf("parse state %q: %w", path, err)
		}
		if loaded.Policy.Mode != "" {
			if err := loaded.Policy.Validate(); err == nil {
				s.state.Policy = loaded.Policy
			}
		}
		if loaded.Cache == nil {
			loaded.Cache = make(map[string]CachedVerdict)
		}
		if loaded.History == nil {
			loaded.History = []HistoryEntry{}
		}
		s.state.Lists = mergeLists(initial.Lists, loaded.Lists)
		s.state.Cache = loaded.Cache
		s.state.History = loaded.History
		s.state.FeedSnapshot = loaded.FeedSnapshot
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read state %q: %w", path, err)
	}

	return s, nil
}

func (s *Store) Policy() config.PolicyConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p := s.state.Policy
	p.DisclosurePatterns = append([]string(nil), p.DisclosurePatterns...)
	return p
}

func (s *Store) SetPolicy(p config.PolicyConfig) error {
	if err := p.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	s.state.Policy = p
	s.state.Cache = make(map[string]CachedVerdict) // Policy changes invalidate cached verdicts immediately.
	err := s.saveLocked()
	s.mu.Unlock()
	return err
}

func (s *Store) Lists() config.ListsConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneLists(s.state.Lists)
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

	var slicePtr *[]string
	switch target + ":" + kind {
	case "allow:artist":
		slicePtr = &s.state.Lists.AllowArtists
	case "allow:channel_id":
		slicePtr = &s.state.Lists.AllowChannelIDs
	case "allow:pattern":
		slicePtr = &s.state.Lists.AllowPatterns
	case "block:artist":
		slicePtr = &s.state.Lists.BlockArtists
	case "block:channel_id":
		slicePtr = &s.state.Lists.BlockChannelIDs
	case "block:pattern":
		slicePtr = &s.state.Lists.BlockPatterns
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

	// Instant exact invalidation (full cache reset for regex patterns).
	if kind == "pattern" {
		s.state.Cache = make(map[string]CachedVerdict)
	} else {
		for k, cv := range s.state.Cache {
			if k == norm ||
				(kind == "artist" && cv.ArtistKey == norm) ||
				(kind == "channel_id" && cv.ChannelKey == norm) {
				delete(s.state.Cache, k)
			}
		}
	}

	return s.saveLocked()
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
	s.mu.RLock()
	defer s.mu.RUnlock()
	cv, ok := s.state.Cache[key]
	if !ok {
		return CachedVerdict{}, false
	}
	if time.Since(cv.CachedAt) > s.cacheTTL {
		return CachedVerdict{}, false
	}
	return cv, true
}

func (s *Store) PutCached(key string, cv CachedVerdict) {
	if key == "" {
		return
	}
	cv.CachedAt = time.Now().UTC()
	s.mu.Lock()
	s.pruneExpiredCacheLocked()
	s.state.Cache[key] = cv
	if err := s.saveLocked(); err != nil {
		slog.Warn("failed to persist verdict cache", "err", err)
	}
	s.mu.Unlock()
}

func (s *Store) pruneExpiredCacheLocked() {
	now := time.Now()
	for k, cv := range s.state.Cache {
		if now.Sub(cv.CachedAt) > s.cacheTTL {
			delete(s.state.Cache, k)
		}
	}
}

func (s *Store) CacheSize() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneExpiredCacheLocked()
	return len(s.state.Cache)
}

func (s *Store) AppendHistory(entry HistoryEntry) {
	if !s.keepHistory || s.maxHistoryEntries <= 0 {
		return
	}
	if entry.Timestamp.IsZero() {
		entry.Timestamp = time.Now().UTC()
	}
	s.mu.Lock()
	s.state.History = append([]HistoryEntry{entry}, s.state.History...)
	if len(s.state.History) > s.maxHistoryEntries {
		s.state.History = s.state.History[:s.maxHistoryEntries]
	}
	if err := s.saveLocked(); err != nil {
		slog.Warn("failed to persist history", "err", err)
	}
	s.mu.Unlock()
}

func (s *Store) History(limit int) []HistoryEntry {
	if !s.keepHistory {
		return []HistoryEntry{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := len(s.state.History)
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]HistoryEntry, n)
	copy(out, s.state.History[:n])
	return out
}

func (s *Store) ClearHistory() error {
	s.mu.Lock()
	s.state.History = []HistoryEntry{}
	err := s.saveLocked()
	s.mu.Unlock()
	return err
}

func (s *Store) FeedSnapshot() *feeds.Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.state.FeedSnapshot == nil {
		return nil
	}
	cloned := cloneFeedSnapshot(*s.state.FeedSnapshot)
	return &cloned
}

func (s *Store) SaveFeedSnapshot(snap feeds.Snapshot) error {
	s.mu.Lock()
	cloned := cloneFeedSnapshot(snap)
	s.state.FeedSnapshot = &cloned
	err := s.saveLocked()
	s.mu.Unlock()
	return err
}

func cloneFeedSnapshot(snap feeds.Snapshot) feeds.Snapshot {
	byA := make(map[string]feeds.Entry, len(snap.ByArtist))
	for k, v := range snap.ByArtist {
		v.Signals = append([]string(nil), v.Signals...)
		byA[k] = v
	}
	byC := make(map[string]feeds.Entry, len(snap.ByChannel))
	for k, v := range snap.ByChannel {
		v.Signals = append([]string(nil), v.Signals...)
		byC[k] = v
	}
	statuses := make([]feeds.FeedStatus, len(snap.Statuses))
	copy(statuses, snap.Statuses)
	return feeds.Snapshot{
		ByArtist:  byA,
		ByChannel: byC,
		Statuses:  statuses,
		UpdatedAt: snap.UpdatedAt,
	}
}

func (s *Store) saveLocked() error {
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".state-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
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
