package feeds

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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
		Score     int      `json:"score"`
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
		score := a.Score
		if score == 0 {
			score = 10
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
			yt := strings.TrimSpace(*item.YouTube)
			if strings.HasPrefix(yt, "UC") {
				entry.ChannelID = yt
			} else if strings.HasPrefix(yt, "@") {
				entry.Handle = yt
			} else if idx := strings.Index(yt, "/channel/"); idx >= 0 {
				entry.ChannelID = strings.Split(yt[idx+len("/channel/"):], "/")[0]
			} else if idx := strings.Index(yt, "/@"); idx >= 0 {
				entry.Handle = "@" + strings.Split(yt[idx+2:], "/")[0]
			} else if yt != "" {
				entry.Handle = "@" + yt
			}
		}
		if entry.Name != "" || entry.ChannelID != "" || entry.Handle != "" {
			out = append(out, entry)
		}
	}
	return out, nil
}

func parseLineList(feedName string, data []byte, allowNames bool) []Entry {
	var out []Entry
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "!") || strings.HasPrefix(line, "#") {
			continue
		}
		// Strip inline comments separated by whitespace + #.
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

// ReplaceFeed replaces entries contributed by a single feed.
func (idx *Index) ReplaceFeed(feedName string, entries []Entry, syncedAt time.Time) {
	idx.mu.Lock()
	defer idx.mu.Unlock()

	for k, v := range idx.byArtist {
		if v.Feed == feedName {
			delete(idx.byArtist, k)
		}
	}
	for k, v := range idx.byChannel {
		if v.Feed == feedName {
			delete(idx.byChannel, k)
		}
	}

	for _, e := range entries {
		e.Feed = feedName
		if nk := normalize.ArtistKey(e.Name); nk != "" {
			if existing, ok := idx.byArtist[nk]; !ok || e.Score >= existing.Score {
				idx.byArtist[nk] = e
			}
		}
		if ck := normalize.ChannelKey(e.ChannelID); ck != "" {
			if existing, ok := idx.byChannel[ck]; !ok || e.Score >= existing.Score {
				idx.byChannel[ck] = e
			}
		}
		if hk := normalize.ChannelKey(e.Handle); hk != "" {
			if existing, ok := idx.byChannel[hk]; !ok || e.Score >= existing.Score {
				idx.byChannel[hk] = e
			}
		}
	}

	st := idx.statuses[feedName]
	st.Name = feedName
	st.EntryCount = len(entries)
	st.LastSync = syncedAt
	st.LastError = ""
	idx.statuses[feedName] = st
}

// SyncAll fetches all enabled feeds concurrently and updates the index atomically per feed.
func (idx *Index) SyncAll(ctx context.Context) error {
	var firstErr error
	var errMu sync.Mutex
	var wg sync.WaitGroup

	for _, src := range idx.sources {
		if !src.Enabled || strings.TrimSpace(src.URL) == "" {
			continue
		}
		wg.Add(1)
		go func(s config.FeedSource) {
			defer wg.Done()
			entries, err := idx.fetchOne(ctx, s)
			if err != nil {
				idx.mu.Lock()
				st := idx.statuses[s.Name]
				st.LastError = err.Error()
				idx.statuses[s.Name] = st
				idx.mu.Unlock()
				errMu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("feed %s: %w", s.Name, err)
				}
				errMu.Unlock()
				return
			}
			idx.ReplaceFeed(s.Name, entries, time.Now().UTC())
		}(src)
	}
	wg.Wait()
	return firstErr
}

func (idx *Index) fetchOne(ctx context.Context, src config.FeedSource) ([]Entry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.URL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "HumanTracks/0.1.0 (+https://github.com/scubadam/human-tracks)")
	resp, err := idx.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBytes))
	if err != nil {
		return nil, err
	}
	return ParseFeed(src.Name, src.Format, body)
}

func (idx *Index) LookupChannel(channelIDOrHandle string, minScore int) (Entry, bool) {
	key := normalize.ChannelKey(channelIDOrHandle)
	if key == "" {
		return Entry{}, false
	}
	idx.mu.RLock()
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
	if snap.ByArtist != nil {
		idx.byArtist = snap.ByArtist
	}
	if snap.ByChannel != nil {
		idx.byChannel = snap.ByChannel
	}
	for _, st := range snap.Statuses {
		if existing, ok := idx.statuses[st.Name]; ok {
			existing.EntryCount = st.EntryCount
			existing.LastSync = st.LastSync
			existing.LastError = st.LastError
			idx.statuses[st.Name] = existing
		}
	}
}
