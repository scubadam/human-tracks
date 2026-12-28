package feeds

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/scubadam/human-tracks/internal/config"
)

func TestParseMankidevJSON(t *testing.T) {
	sample := []byte(`{
		"version": 1,
		"updated": "2026-12-27",
		"count": 2,
		"artists": [
			{"name": "Synth Farm Alpha", "channelId": "UC0000000000000000000001", "score": 9, "signals": ["all_recent","fast_output"]},
			{"name": "Low Score Borderline", "channelId": "UC0000000000000000000002", "score": 3, "signals": ["all_recent"]}
		]
	}`)
	entries, err := ParseFeed("mankidev", FormatMankidevJSON, sample)
	if err != nil {
		t.Fatalf("ParseFeed error = %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}

	idx := NewIndex(nil, nil)
	idx.ReplaceFeed("mankidev", entries, idx.ExportSnapshot().UpdatedAt)

	if _, ok := idx.LookupArtist("Synth Farm Alpha - Topic", 6); !ok {
		t.Error("expected high-score artist match")
	}
	if _, ok := idx.LookupChannel("UC0000000000000000000001", 6); !ok {
		t.Error("expected high-score channel match")
	}
	if _, ok := idx.LookupArtist("Low Score Borderline", 6); ok {
		t.Error("expected low-score artist to be filtered below minScore 6")
	}

	// Regression: explicit score: 0 must stay 0 (not coerced to 10).
	zeroSample := []byte(`{"version":1,"artists":[{"name":"Zero Score","score":0}]}`)
	zeroEntries, err := ParseFeed("mankidev", FormatMankidevJSON, zeroSample)
	if err != nil || len(zeroEntries) != 1 || zeroEntries[0].Score != 0 {
		t.Fatalf("expected explicit score 0 preserved, got %+v err=%v", zeroEntries, err)
	}
}

func TestFeedReplacePreservesOtherFeedAndYouTubeURLSanity(t *testing.T) {
	ch, h := extractYouTubeIdentity("https://www.youtube.com/channel/UC1234567890abcdef?si=abc")
	if ch != "UC1234567890abcdef" || h != "" {
		t.Fatalf("unexpected identity: ch=%q h=%q", ch, h)
	}
	ch, h = extractYouTubeIdentity("https://www.youtube.com/c/CustomLegacyName")
	if ch != "" || h != "" {
		t.Fatalf("expected /c/ URL not converted to bogus handle, got ch=%q h=%q", ch, h)
	}

	idx := NewIndex(nil, nil)
	idx.ReplaceFeed("feed-a", []Entry{{Name: "Shared Bot", Score: 8}}, idx.ExportSnapshot().UpdatedAt)
	idx.ReplaceFeed("feed-b", []Entry{{Name: "Shared Bot", Score: 9}}, idx.ExportSnapshot().UpdatedAt)
	idx.ReplaceFeed("feed-b", nil, idx.ExportSnapshot().UpdatedAt)
	if e, ok := idx.LookupArtist("Shared Bot", 6); !ok || e.Feed != "feed-a" {
		t.Fatalf("expected feed-a entry preserved after feed-b cleared, got (%+v, %v)", e, ok)
	}
}

func TestParseSoulOverAIJSONIgnoresRemoved(t *testing.T) {
	sample := []byte(`[
		{"id":"active-ai","name":"Active AI Band","removed":false,"youtube":"https://www.youtube.com/channel/UC1111111111111111111111"},
		{"id":"handle-ai","name":"Handle AI Band","removed":false,"youtube":"@HandleAIBand"},
		{"id":"human-removed","name":"False Positive Human Band","removed":true,"youtube":"UC2222222222222222222222"}
	]`)
	entries, err := ParseFeed("soul-over-ai", FormatSoulOverAIJSON, sample)
	if err != nil {
		t.Fatalf("ParseFeed error = %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2 (removed must be skipped)", len(entries))
	}
	idx := NewIndex(nil, nil)
	idx.ReplaceFeed("soul-over-ai", entries, idx.ExportSnapshot().UpdatedAt)

	if _, ok := idx.LookupChannel("UC1111111111111111111111", 1); !ok {
		t.Error("expected channel ID extracted from youtube URL")
	}
	if _, ok := idx.LookupChannel("@handleaiband", 1); !ok {
		t.Error("expected case-insensitive @handle lookup")
	}
	if _, ok := idx.LookupArtist("False Positive Human Band", 1); ok {
		t.Error("removed=true entry must NOT be indexed")
	}
}

func TestParseAiSListTxt(t *testing.T) {
	sample := []byte(`! AI Block Community Blocklist
# Secondary comment

@ExampleAiChannel
UC3333333333333333333333 # trailing note
`)
	entries, err := ParseFeed("aislist", FormatAiSListTxt, sample)
	if err != nil {
		t.Fatalf("ParseFeed error = %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
	idx := NewIndex(nil, nil)
	idx.ReplaceFeed("aislist", entries, idx.ExportSnapshot().UpdatedAt)
	if _, ok := idx.LookupChannel("@exampleaichannel", 1); !ok {
		t.Error("expected @handle match")
	}
	if _, ok := idx.LookupChannel("UC3333333333333333333333", 1); !ok {
		t.Error("expected UC channel ID match")
	}
}

func TestSyncAllFetchesHTTPFeeds(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mankidev.json":
			_, _ = w.Write([]byte(`{"version":1,"artists":[{"name":"Mock AI","channelId":"UC9999999999999999999999","score":8}]}`))
		case "/custom.txt":
			_, _ = w.Write([]byte("# comment\nCustom Blocked Band\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	idx := NewIndex([]config.FeedSource{
		{Name: "mankidev", URL: srv.URL + "/mankidev.json", Format: FormatMankidevJSON, Enabled: true},
		{Name: "custom", URL: srv.URL + "/custom.txt", Format: FormatAuto, Enabled: true},
	}, srv.Client())

	if err := idx.SyncAll(context.Background()); err != nil {
		t.Fatalf("SyncAll error = %v", err)
	}
	if _, ok := idx.LookupArtist("Mock AI", 6); !ok {
		t.Error("expected Mock AI from synced HTTP feed")
	}
	if _, ok := idx.LookupArtist("Custom Blocked Band", 6); !ok {
		t.Error("expected Custom Blocked Band from auto-parsed TXT feed")
	}
}

func openTestSQLiteDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	for _, p := range []string{
		`PRAGMA journal_mode = WAL`,
		`PRAGMA synchronous = NORMAL`,
		`PRAGMA busy_timeout = 5000`,
		`PRAGMA temp_store = MEMORY`,
		`PRAGMA cache_size = -4000`,
	} {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			t.Fatalf("pragma %q: %v", p, err)
		}
	}
	return db
}

func TestSQLiteIndexQueryPlanPrecedencePersistenceAndMemory(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "feeds.db")
	db := openTestSQLiteDB(t, dbPath)

	failFeed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fail-later.txt" {
			if failFeed {
				http.Error(w, "upstream outage", http.StatusBadGateway)
				return
			}
			_, _ = w.Write([]byte("UC4444444444444444444444\n"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	sources := []config.FeedSource{
		{Name: "feed-a", URL: srv.URL + "/a.json", Format: FormatMankidevJSON, Enabled: true},
		{Name: "feed-b", URL: srv.URL + "/b.json", Format: FormatMankidevJSON, Enabled: true},
		{Name: "flaky", URL: srv.URL + "/fail-later.txt", Format: FormatAiSListTxt, Enabled: true},
	}
	idx := NewIndex(sources, srv.Client())
	if err := idx.AttachDB(db); err != nil {
		t.Fatalf("AttachDB error = %v", err)
	}

	// 1. Verify EXPLAIN QUERY PLAN uses partial composite indexes with zero table scans.
	for name, tc := range map[string]struct {
		query string
		args  []any
	}{
		"LookupArtist":  {query: lookupArtistSQL, args: []any{"synth artist", 6}},
		"LookupChannel": {query: lookupChannelSQL, args: []any{"UC1234567890abcdef", 6, "UC1234567890abcdef", 6}},
	} {
		rows, err := db.Query("EXPLAIN QUERY PLAN "+tc.query, tc.args...)
		if err != nil {
			t.Fatalf("EXPLAIN %s error = %v", name, err)
		}
		var planLines []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				_ = rows.Close()
				t.Fatalf("scan EXPLAIN %s: %v", name, err)
			}
			planLines = append(planLines, detail)
		}
		_ = rows.Close()
		plan := strings.Join(planLines, " | ")
		if strings.Contains(plan, "SCAN feed_entries") {
			t.Fatalf("%s unexpectedly performed full table scan: %s", name, plan)
		}
		if !strings.Contains(plan, "USING INDEX") {
			t.Fatalf("%s did not use an index: %s", name, plan)
		}
	}

	// 2. Verify normalization, case-sensitivity, score precedence, and per-feed retention.
	now := time.Now().UTC()
	idx.ReplaceFeed("feed-a", []Entry{
		{Name: "Overlap   Act - Topic", ChannelID: "UCAAAAAAAAAAAAAAAAAAAAAA", Score: 3},
		{Name: "Handle Act", Handle: "@MixedCaseHandle", Score: 8, Signals: []string{"sig_a"}},
	}, now)
	idx.ReplaceFeed("feed-b", []Entry{
		{Name: "overlap act", ChannelID: "UCAAAAAAAAAAAAAAAAAAAAAA", Score: 9, Signals: []string{"sig_b"}},
	}, now)

	if e, ok := idx.LookupArtist("Overlap Act - Topic", 6); !ok || e.Feed != "feed-b" || e.Score != 9 {
		t.Fatalf("expected highest score entry from feed-b, got (%+v, %v)", e, ok)
	}
	if _, ok := idx.LookupChannel("UCaaaaaaaaaaaaaaaaaaaaaa", 6); ok {
		t.Fatal("UC channel ID lookup must remain case-sensitive")
	}
	if _, ok := idx.LookupChannel("@mixedcasehandle", 6); !ok {
		t.Fatal("@handle lookup must be case-insensitive")
	}
	idx.ReplaceFeed("feed-b", nil, now)
	if e, ok := idx.LookupArtist("overlap act", 1); !ok || e.Feed != "feed-a" || e.Score != 3 {
		t.Fatalf("expected feed-a entry preserved after feed-b cleared, got (%+v, %v)", e, ok)
	}

	// 3. Verify failed sync keeps existing SQLite rows intact.
	if err := idx.syncMatching(context.Background(), func(s config.FeedSource) bool { return s.Name == "flaky" }); err != nil {
		t.Fatalf("initial flaky sync error = %v", err)
	}
	failFeed = true
	if err := idx.syncMatching(context.Background(), func(s config.FeedSource) bool { return s.Name == "flaky" }); err == nil {
		t.Fatal("expected error on simulated feed outage")
	}
	if _, ok := idx.LookupChannel("UC4444444444444444444444", 1); !ok {
		t.Fatal("failed sync must retain prior SQLite rows")
	}

	// 4. Verify persistence across DB close + reopen.
	if err := db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	db2 := openTestSQLiteDB(t, dbPath)
	t.Cleanup(func() { _ = db2.Close() })
	idx2 := NewIndex(sources, srv.Client())
	if err := idx2.AttachDB(db2); err != nil {
		t.Fatalf("reattach db2: %v", err)
	}
	if _, ok := idx2.LookupChannel("UC4444444444444444444444", 1); !ok {
		t.Fatal("expected SQLite feed rows persisted after reopen")
	}
	foundErr := false
	for _, st := range idx2.Statuses() {
		if st.Name == "flaky" && strings.Contains(st.LastError, "502") {
			foundErr = true
		}
	}
	if !foundErr {
		t.Fatalf("expected persisted LastError for flaky feed, got %+v", idx2.Statuses())
	}

	// 5. Verify 120,000 entries live in SQLite with low Go heap and fast indexed lookups.
	big := make([]Entry, 0, 120000)
	for i := 0; i < 20000; i++ {
		big = append(big, Entry{Name: fmt.Sprintf("Synthetic Artist %d", i), Score: 8})
	}
	for i := 0; i < 100000; i++ {
		big = append(big, Entry{ChannelID: fmt.Sprintf("UC%022d", i), Score: 10})
	}
	idx2.ReplaceFeed("feed-b", big, now)
	big = nil
	runtime.GC()

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	if ms.HeapAlloc >= 30<<20 {
		t.Fatalf("expected Go HeapAlloc < 30 MiB with 120k SQLite entries, got %.2f MiB", float64(ms.HeapAlloc)/(1024*1024))
	}

	start := time.Now()
	if _, ok := idx2.LookupArtist("Synthetic Artist 19999 - Topic", 6); !ok {
		t.Fatal("expected indexed hit for synthetic artist")
	}
	if _, ok := idx2.LookupChannel("UC0000000000000000099999", 6); !ok {
		t.Fatal("expected indexed hit for synthetic channel")
	}
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("indexed lookups took unexpectedly long: %v", elapsed)
	}
	a, c := idx2.Totals()
	if a < 20000 || c < 100000 {
		t.Fatalf("unexpected totals after 120k load: artists=%d channels=%d", a, c)
	}
}
