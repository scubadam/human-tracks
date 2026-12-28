package feeds

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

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
