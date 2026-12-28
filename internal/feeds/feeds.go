package feeds

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/scubadam/human-tracks/internal/config"
	"github.com/scubadam/human-tracks/internal/normalize"
)

const (
	FormatMankidevJSON   = "mankidev_json"
	FormatSoulOverAIJSON = "soul_over_ai_json"
	FormatAiSListTxt     = "aislist_txt"
	FormatAuto           = "auto"

	maxFeedBytes = 25 << 20 // 25 MiB cap per feed
)

type Entry struct {
	Feed      string   `json:"feed"`
	Name      string   `json:"name,omitempty"`
	ChannelID string   `json:"channel_id,omitempty"`
	Handle    string   `json:"handle,omitempty"`
	Score     int      `json:"score"`
	Signals   []string `json:"signals,omitempty"`
}

type FeedStatus struct {
	Name       string    `json:"name"`
	URL        string    `json:"url"`
	Format     string    `json:"format"`
	Enabled    bool      `json:"enabled"`
	EntryCount int       `json:"entry_count"`
	LastSync   time.Time `json:"last_sync,omitempty"`
	LastError  string    `json:"last_error,omitempty"`
}

type Snapshot struct {
	ByArtist   map[string]Entry `json:"by_artist"`
	ByChannel  map[string]Entry `json:"by_channel"`
	Statuses   []FeedStatus     `json:"statuses"`
	UpdatedAt  time.Time        `json:"updated_at"`
}

type Index struct {
	mu         sync.RWMutex
	db         *sql.DB
	dbArtists  int
	dbChannels int
	perFeed    map[string][]Entry
	byArtist   map[string]Entry
	byChannel  map[string]Entry
	statuses   map[string]FeedStatus
	httpClient *http.Client
	sources    []config.FeedSource
}

func NewIndex(sources []config.FeedSource, client *http.Client) *Index {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	statuses := make(map[string]FeedStatus, len(sources))
	for _, s := range sources {
		statuses[s.Name] = FeedStatus{
			Name:    s.Name,
			URL:     s.URL,
			Format:  s.Format,
			Enabled: s.Enabled,
		}
	}
	copied := make([]config.FeedSource, len(sources))
	copy(copied, sources)
	return &Index{
		perFeed:    make(map[string][]Entry),
		byArtist:   make(map[string]Entry),
		byChannel:  make(map[string]Entry),
		statuses:   statuses,
		httpClient: client,
		sources:    copied,
	}
}

// ParseFeed parses a raw feed payload according to format.
func ParseFeed(feedName, format string, data []byte) ([]Entry, error) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case FormatMankidevJSON:
		return parseMankidev(feedName, data)
	case FormatSoulOverAIJSON:
		return parseSoulOverAI(feedName, data)
	case FormatAiSListTxt:
		return parseLineList(feedName, data, false), nil
	case FormatAuto, "custom", "":
		return parseAuto(feedName, data)
	default:
		return nil, fmt.Errorf("unsupported feed format %q", format)
	}
}

type mankidevPayload struct {
	Version int `json:"version"`
	Artists []struct {
		Name      string   `json:"name"`
		ChannelID string   `json:"channelId"`
		Score     *int     `json:"score"`
		Signals   []string `json:"signals"`
	} `json:"artists"`
}

func parseMankidev(feedName string, data []byte) ([]Entry, error) {
	var p mankidevPayload
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("parse mankidev json: %w", err)
	}
	out := make([]Entry, 0, len(p.Artists))
	for _, a := range p.Artists {
		if strings.TrimSpace(a.Name) == "" && strings.TrimSpace(a.ChannelID) == "" {
			continue
		}
		score := 10
		if a.Score != nil {
			score = *a.Score
		}
		out = append(out, Entry{
			Feed:      feedName,
			Name:      strings.TrimSpace(a.Name),
			ChannelID: strings.TrimSpace(a.ChannelID),
			Score:     score,
			Signals:   a.Signals,
		})
	}
	return out, nil
}

type soulOverAIArtist struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Removed bool     `json:"removed"`
	YouTube *string  `json:"youtube"`
	Markers []string `json:"markers"`
}

func parseSoulOverAI(feedName string, data []byte) ([]Entry, error) {
	var items []soulOverAIArtist
	if err := json.Unmarshal(data, &items); err != nil {
		return nil, fmt.Errorf("parse soul-over-ai json: %w", err)
	}
	out := make([]Entry, 0, len(items))
	for _, item := range items {
		if item.Removed {
			continue
		}
		entry := Entry{
			Feed:    feedName,
			Name:    strings.TrimSpace(item.Name),
			Score:   10,
			Signals: item.Markers,
		}
		if item.YouTube != nil {
			chID, handle := extractYouTubeIdentity(*item.YouTube)
			entry.ChannelID = chID
			entry.Handle = handle
		}
		if entry.Name != "" || entry.ChannelID != "" || entry.Handle != "" {
			out = append(out, entry)
		}
	}
	return out, nil
}

func extractYouTubeIdentity(raw string) (channelID, handle string) {
	yt := strings.TrimSpace(raw)
	if yt == "" {
		return "", ""
	}
	if strings.HasPrefix(yt, "UC") && len(yt) >= 16 && !strings.ContainsAny(yt, " \t/?#") {
		return yt, ""
	}
	if strings.HasPrefix(yt, "@") {
		if idx := strings.IndexAny(yt, "?#/"); idx >= 0 {
			return "", yt[:idx]
		}
		return "", yt
	}
	if u, err := url.Parse(yt); err == nil && u.Host != "" {
		p := strings.Trim(u.Path, "/")
		if strings.HasPrefix(p, "channel/") {
			id := strings.Split(strings.TrimPrefix(p, "channel/"), "/")[0]
			if strings.HasPrefix(id, "UC") && len(id) >= 16 {
				return id, ""
			}
		}
		if strings.HasPrefix(p, "@") {
			return "", "@" + strings.Split(strings.TrimPrefix(p, "@"), "/")[0]
		}
		return "", ""
	}
	if !strings.ContainsAny(yt, " \t:/?#") {
		return "", "@" + yt
	}
	return "", ""
}

func parseLineList(feedName string, data []byte, allowNames bool) []Entry {
	var out []Entry
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "!") || strings.HasPrefix(line, "#") {
			continue
		}
		if idx := strings.Index(line, " #"); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if strings.HasPrefix(line, "UC") && len(line) >= 16 && !strings.ContainsAny(line, " \t/") {
			out = append(out, Entry{Feed: feedName, ChannelID: line, Score: 10})
		} else if strings.HasPrefix(line, "@") {
			out = append(out, Entry{Feed: feedName, Handle: line, Score: 10})
		} else if allowNames {
			out = append(out, Entry{Feed: feedName, Name: line, Score: 10})
		}
	}
	return out
}

func parseAuto(feedName string, data []byte) ([]Entry, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var names []string
		if err := json.Unmarshal(trimmed, &names); err == nil {
			out := make([]Entry, 0, len(names))
			for _, n := range names {
				n = strings.TrimSpace(n)
				if n == "" {
					continue
				}
				if strings.HasPrefix(n, "UC") && len(n) >= 16 {
					out = append(out, Entry{Feed: feedName, ChannelID: n, Score: 10})
				} else if strings.HasPrefix(n, "@") {
					out = append(out, Entry{Feed: feedName, Handle: n, Score: 10})
				} else {
					out = append(out, Entry{Feed: feedName, Name: n, Score: 10})
				}
			}
			return out, nil
		}
		return parseSoulOverAI(feedName, trimmed)
	}
	if trimmed[0] == '{' {
		return parseMankidev(feedName, trimmed)
	}
	// CSV detection (simple two-column name,channel_id if first row contains a comma and header).
	if bytes.Contains(bytes.SplitN(trimmed, []byte("\n"), 2)[0], []byte(",")) {
		r := csv.NewReader(bytes.NewReader(trimmed))
		r.FieldsPerRecord = -1
		rows, err := r.ReadAll()
		if err == nil && len(rows) > 0 {
			var out []Entry
			for i, row := range rows {
				if len(row) == 0 {
					continue
				}
				first := strings.TrimSpace(row[0])
				if i == 0 && (strings.EqualFold(first, "name") || strings.EqualFold(first, "artist")) {
					continue
				}
				if first == "" || strings.HasPrefix(first, "#") {
					continue
				}
				e := Entry{Feed: feedName, Name: first, Score: 10}
				if len(row) > 1 {
					ch := strings.TrimSpace(row[1])
					if strings.HasPrefix(ch, "UC") {
						e.ChannelID = ch
					} else if strings.HasPrefix(ch, "@") {
						e.Handle = ch
					}
				}
				out = append(out, e)
			}
			return out, nil
		}
	}
	return parseLineList(feedName, trimmed, true), nil
}

// ReplaceFeed replaces entries contributed by a single feed and updates the index
// so overlapping entries from other feeds are never dropped.
func (idx *Index) ReplaceFeed(feedName string, entries []Entry, syncedAt time.Time) {
	idx.mu.RLock()
	db := idx.db
	idx.mu.RUnlock()
	if db != nil {
		if err := idx.replaceFeedDB(db, feedName, entries, syncedAt); err != nil {
			slog.Warn("failed to persist feed entries to sqlite", "feed", feedName, "err", err)
			idx.mu.Lock()
			st := idx.statuses[feedName]
			st.LastError = err.Error()
			idx.statuses[feedName] = st
			idx.mu.Unlock()
		}
		return
	}

	idx.mu.Lock()
	defer idx.mu.Unlock()

	copied := make([]Entry, len(entries))
	for i, e := range entries {
		e.Feed = feedName
		e.Signals = append([]string(nil), e.Signals...)
		copied[i] = e
	}
	if idx.perFeed == nil {
		idx.perFeed = make(map[string][]Entry)
	}
	idx.perFeed[feedName] = copied
	idx.rebuildLocked()

	st := idx.statuses[feedName]
	st.Name = feedName
	st.EntryCount = len(copied)
	st.LastSync = syncedAt
	st.LastError = ""
	idx.statuses[feedName] = st
}

func (idx *Index) rebuildLocked() {
	byA := make(map[string]Entry)
	byC := make(map[string]Entry)
	for _, list := range idx.perFeed {
		for _, e := range list {
			if nk := normalize.ArtistKey(e.Name); nk != "" {
				if existing, ok := byA[nk]; !ok || e.Score >= existing.Score {
					byA[nk] = e
				}
			}
			if ck := normalize.ChannelKey(e.ChannelID); ck != "" {
				if existing, ok := byC[ck]; !ok || e.Score >= existing.Score {
					byC[ck] = e
				}
			}
			if hk := normalize.ChannelKey(e.Handle); hk != "" {
				if existing, ok := byC[hk]; !ok || e.Score >= existing.Score {
					byC[hk] = e
				}
			}
		}
	}
	idx.byArtist = byA
	idx.byChannel = byC
}

// SyncAll fetches all enabled feeds sequentially and updates the index atomically per feed.
func (idx *Index) SyncAll(ctx context.Context) error {
	return idx.syncMatching(ctx, func(config.FeedSource) bool { return true })
}

// SyncDue refreshes only enabled feeds whose configured SyncIntervalHours has elapsed
// or that have not yet populated any entries.
func (idx *Index) SyncDue(ctx context.Context) error {
	now := time.Now().UTC()
	return idx.syncMatching(ctx, func(s config.FeedSource) bool {
		idx.mu.RLock()
		st := idx.statuses[s.Name]
		idx.mu.RUnlock()
		if st.LastSync.IsZero() || st.EntryCount == 0 {
			return true
		}
		interval := time.Duration(s.SyncIntervalHours) * time.Hour
		if interval <= 0 {
			interval = 24 * time.Hour
		}
		return now.Sub(st.LastSync) >= interval
	})
}

func (idx *Index) syncMatching(ctx context.Context, shouldSync func(config.FeedSource) bool) error {
	var firstErr error
	for _, src := range idx.sources {
		if !src.Enabled || strings.TrimSpace(src.URL) == "" || !shouldSync(src) {
			continue
		}
		if err := ctx.Err(); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			break
		}
		entries, err := idx.fetchOne(ctx, src)
		if err != nil {
			idx.mu.Lock()
			db := idx.db
			st := idx.statuses[src.Name]
			st.LastError = err.Error()
			idx.statuses[src.Name] = st
			idx.mu.Unlock()
			if db != nil {
				if pErr := idx.persistFeedErrorDB(db, src.Name, st, st.LastError); pErr != nil {
					slog.Warn("failed to persist feed sync error", "feed", src.Name, "err", pErr)
				}
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("feed %s: %w", src.Name, err)
			}
			continue
		}
		idx.ReplaceFeed(src.Name, entries, time.Now().UTC())
	}
	return firstErr
}

func (idx *Index) fetchOne(ctx context.Context, src config.FeedSource) ([]Entry, error) {
	parsedURL, err := url.Parse(strings.TrimSpace(src.URL))
	if err != nil || (parsedURL.Scheme != "https" && parsedURL.Scheme != "http") {
		return nil, fmt.Errorf("invalid feed URL scheme for %q", src.URL)
	}
	if strings.EqualFold(parsedURL.Hostname(), "169.254.169.254") {
		return nil, fmt.Errorf("disallowed feed host %q", parsedURL.Hostname())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.URL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "HumanTracks/0.2.0 (+https://github.com/scubadam/human-tracks)")
	resp, err := idx.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxFeedBytes {
		return nil, fmt.Errorf("feed exceeds maximum allowed size (%d bytes)", maxFeedBytes)
	}
	return ParseFeed(src.Name, src.Format, body)
}

func (idx *Index) LookupChannel(channelIDOrHandle string, minScore int) (Entry, bool) {
	key := normalize.ChannelKey(channelIDOrHandle)
	if key == "" {
		return Entry{}, false
	}
	idx.mu.RLock()
	db := idx.db
	if db != nil {
		idx.mu.RUnlock()
		return lookupChannelDB(db, key, minScore)
	}
	defer idx.mu.RUnlock()
	e, ok := idx.byChannel[key]
	if !ok || e.Score < minScore {
		return Entry{}, false
	}
	return e, true
}

func (idx *Index) LookupArtist(artist string, minScore int) (Entry, bool) {
	key := normalize.ArtistKey(artist)
	if key == "" {
		return Entry{}, false
	}
	idx.mu.RLock()
	db := idx.db
	if db != nil {
		idx.mu.RUnlock()
		return lookupArtistDB(db, key, minScore)
	}
	defer idx.mu.RUnlock()
	e, ok := idx.byArtist[key]
	if !ok || e.Score < minScore {
		return Entry{}, false
	}
	return e, true
}

func (idx *Index) Statuses() []FeedStatus {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	out := make([]FeedStatus, 0, len(idx.sources))
	for _, s := range idx.sources {
		st, ok := idx.statuses[s.Name]
		if !ok {
			st = FeedStatus{Name: s.Name, URL: s.URL, Format: s.Format, Enabled: s.Enabled}
		}
		out = append(out, st)
	}
	return out
}

func (idx *Index) Totals() (artists, channels int) {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	if idx.db != nil {
		return idx.dbArtists, idx.dbChannels
	}
	return len(idx.byArtist), len(idx.byChannel)
}

func (idx *Index) ExportSnapshot() Snapshot {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	byA := make(map[string]Entry, len(idx.byArtist))
	for k, v := range idx.byArtist {
		byA[k] = v
	}
	byC := make(map[string]Entry, len(idx.byChannel))
	for k, v := range idx.byChannel {
		byC[k] = v
	}
	return Snapshot{
		ByArtist:  byA,
		ByChannel: byC,
		Statuses:  idx.statusesSliceLocked(),
		UpdatedAt: time.Now().UTC(),
	}
}

func (idx *Index) statusesSliceLocked() []FeedStatus {
	out := make([]FeedStatus, 0, len(idx.sources))
	for _, s := range idx.sources {
		out = append(out, idx.statuses[s.Name])
	}
	return out
}

func (idx *Index) LoadSnapshot(snap Snapshot) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	byA := make(map[string]Entry, len(snap.ByArtist))
	for k, v := range snap.ByArtist {
		v.Signals = append([]string(nil), v.Signals...)
		byA[k] = v
	}
	byC := make(map[string]Entry, len(snap.ByChannel))
	for k, v := range snap.ByChannel {
		v.Signals = append([]string(nil), v.Signals...)
		byC[k] = v
	}
	idx.byArtist = byA
	idx.byChannel = byC
	// Re-seed perFeed from loaded snapshot so subsequent ReplaceFeed preserves entries.
	perFeed := make(map[string][]Entry)
	seen := make(map[string]struct{})
	addUnique := func(e Entry) {
		sig := e.Feed + "|" + e.Name + "|" + e.ChannelID + "|" + e.Handle
		if _, ok := seen[sig]; ok {
			return
		}
		seen[sig] = struct{}{}
		perFeed[e.Feed] = append(perFeed[e.Feed], e)
	}
	for _, e := range byA {
		addUnique(e)
	}
	for _, e := range byC {
		addUnique(e)
	}
	idx.perFeed = perFeed
	for _, st := range snap.Statuses {
		if existing, ok := idx.statuses[st.Name]; ok {
			existing.EntryCount = st.EntryCount
			existing.LastSync = st.LastSync
			existing.LastError = st.LastError
			idx.statuses[st.Name] = existing
		}
	}
}
