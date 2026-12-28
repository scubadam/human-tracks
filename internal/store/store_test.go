package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/scubadam/human-tracks/internal/config"
	"github.com/scubadam/human-tracks/internal/feeds"
)

func TestStorePersistenceAndCacheInvalidation(t *testing.T) {
	dir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = dir

	s, err := Open(dir, cfg)
	if err != nil {
		t.Fatalf("Open error = %v", err)
	}

	s.PutCached("echo band", CachedVerdict{Verdict: "SKIP", Action: "skip_only", MatchedRule: "community_blocklist_artist"})
	if _, ok := s.GetCached("echo band"); !ok {
		t.Fatal("expected cached verdict")
	}

	if err := s.ModifyList("allow", true, "artist", "Echo Band"); err != nil {
		t.Fatalf("ModifyList error = %v", err)
	}
	if _, ok := s.GetCached("echo band"); ok {
		t.Fatal("expected cache entry for 'echo band' to be invalidated on allowlist add")
	}

	// Regression: invalid regex, empty normalized key, and unrelated short-name invalidation.
	if err := s.ModifyList("block", true, "pattern", "[unclosed"); err == nil {
		t.Fatal("expected error for invalid regex pattern")
	}
	if err := s.ModifyList("block", true, "artist", " - Topic "); err == nil {
		t.Fatal("expected error for empty normalized artist key")
	}
	s.PutCached("rainbow", CachedVerdict{Verdict: "ALLOW", ArtistKey: "rainbow"})
	s.PutCached("ai", CachedVerdict{Verdict: "ALLOW", ArtistKey: "ai"})
	s.PutCached("chkey1", CachedVerdict{Verdict: "ALLOW", ChannelKey: "UC0000000000000000000011"})
	if err := s.ModifyList("block", true, "artist", "ai"); err != nil {
		t.Fatalf("ModifyList short artist error = %v", err)
	}
	if _, ok := s.GetCached("rainbow"); !ok {
		t.Fatal("exact cache invalidation must not evict unrelated 'rainbow' when blocking 'ai'")
	}
	if _, ok := s.GetCached("ai"); ok {
		t.Fatal("expected 'ai' cache entry evicted")
	}
	if err := s.ModifyList("block", true, "channel_id", "UC0000000000000000000011"); err != nil {
		t.Fatalf("ModifyList channel error = %v", err)
	}
	if _, ok := s.GetCached("chkey1"); ok {
		t.Fatal("expected channel cache entry evicted")
	}

	// Regex pattern mutation clears full cache.
	if err := s.ModifyList("block", true, "pattern", "^spam.*"); err != nil {
		t.Fatalf("ModifyList pattern error = %v", err)
	}
	if s.CacheSize() != 0 {
		t.Fatalf("expected full cache reset after pattern change, got %d", s.CacheSize())
	}

	s.AppendHistory(HistoryEntry{Artist: "Echo Band", Verdict: "ALLOW", Action: "none", MatchedRule: "user_allowlist"})
	s.AppendHistory(HistoryEntry{Artist: "Second Band", Verdict: "SKIP", Action: "skip_only", MatchedRule: "user_blocklist"})

	if err := s.Close(); err != nil {
		t.Fatalf("Close error = %v", err)
	}

	// Reopen from SQLite to verify persistence and newest-first history ordering.
	s2, err := Open(dir, cfg)
	if err != nil {
		t.Fatalf("reopen error = %v", err)
	}
	t.Cleanup(func() { _ = s2.Close() })

	if len(s2.Lists().AllowArtists) != 1 || s2.Lists().AllowArtists[0] != "Echo Band" {
		t.Fatalf("persisted allow artists mismatch: %+v", s2.Lists().AllowArtists)
	}
	hist := s2.History(10)
	if len(hist) != 2 || hist[0].Artist != "Second Band" || hist[1].Artist != "Echo Band" {
		t.Fatalf("unexpected persisted history ordering: %+v", hist)
	}
	if err := s2.ClearHistory(); err != nil {
		t.Fatalf("ClearHistory error = %v", err)
	}
	if len(s2.History(10)) != 0 {
		t.Fatal("expected empty history after clear")
	}
}

func TestLegacyStateJSONMigrationToSQLite(t *testing.T) {
	dir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = dir

	now := time.Now().UTC()
	legacy := PersistedState{
		Policy: config.PolicyConfig{
			Mode:                      config.ModeStrict,
			DefaultAction:             "skip_only",
			MinFeedScore:              7,
			ProtectKnownHumanHomonyms: true,
			SkipOnAIDisclosure:        true,
			CollabPolicy:              config.CollabPolicyAnyBlocked,
			MaxReleaseVelocityPerYear: 15,
			HumanCutoffYear:           2023,
			SkipDedupSeconds:          15,
			MaxConsecutiveSkips:       3,
			CooldownSeconds:           60,
			DisclosurePatterns:        []string{`(?i)\bmade with suno\b`},
		},
		Lists: config.ListsConfig{
			AllowArtists: []string{"Real Legacy Band"},
		},
		Cache: map[string]CachedVerdict{
			"fresh band": {
				Verdict:     "ALLOW",
				Action:      "none",
				MatchedRule: "verified_human_footprint",
				ArtistKey:   "fresh band",
				CachedAt:    now,
			},
			"stale band": {
				Verdict:     "ALLOW",
				Action:      "none",
				MatchedRule: "verified_human_footprint",
				ArtistKey:   "stale band",
				CachedAt:    now.Add(-time.Duration(cfg.Privacy.CacheTTLHours+24) * time.Hour),
			},
		},
		History: []HistoryEntry{
			{Timestamp: now, Artist: "Newest Track", Verdict: "ALLOW", Action: "none", MatchedRule: "verified_human_footprint"},
			{Timestamp: now.Add(-time.Minute), Artist: "Older Track", Verdict: "SKIP", Action: "skip_only", MatchedRule: "community_blocklist_artist"},
		},
		FeedSnapshot: &feeds.Snapshot{
			ByArtist: map[string]feeds.Entry{
				"legacy ai": {Feed: "mankidev", Name: "Legacy AI", ChannelID: "UC0000000000000000000099", Score: 9, Signals: []string{"fast_output"}},
			},
			ByChannel: map[string]feeds.Entry{
				"UC0000000000000000000099": {Feed: "mankidev", Name: "Legacy AI", ChannelID: "UC0000000000000000000099", Score: 9, Signals: []string{"fast_output"}},
			},
			Statuses: []feeds.FeedStatus{
				{Name: "mankidev", URL: "https://example.invalid/feed.json", Format: feeds.FormatMankidevJSON, Enabled: true, EntryCount: 1, LastSync: now},
			},
			UpdatedAt: now,
		},
	}

	raw, err := json.MarshalIndent(legacy, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	legacyPath := filepath.Join(dir, legacyStateFilename)
	if err := os.WriteFile(legacyPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := Open(dir, cfg)
	if err != nil {
		t.Fatalf("Open with legacy state.json failed: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	if _, err := os.Stat(legacyPath); !os.IsNotExist(err) {
		t.Fatalf("expected legacy state.json renamed away, stat err=%v", err)
	}
	if _, err := os.Stat(legacyPath + ".migrated"); err != nil {
		t.Fatalf("expected state.json.migrated backup, stat err=%v", err)
	}
	if s.Policy().Mode != config.ModeStrict || s.Policy().MinFeedScore != 7 {
		t.Fatalf("migrated policy mismatch: %+v", s.Policy())
	}
	if len(s.Lists().AllowArtists) != 1 || s.Lists().AllowArtists[0] != "Real Legacy Band" {
		t.Fatalf("migrated lists mismatch: %+v", s.Lists())
	}
	if _, ok := s.GetCached("fresh band"); !ok {
		t.Fatal("expected fresh cached verdict migrated")
	}
	if _, ok := s.GetCached("stale band"); ok {
		t.Fatal("expected stale cached verdict excluded during migration")
	}
	hist := s.History(10)
	if len(hist) != 2 || hist[0].Artist != "Newest Track" || hist[1].Artist != "Older Track" {
		t.Fatalf("migrated history order mismatch: %+v", hist)
	}

	idx := feeds.NewIndex([]config.FeedSource{
		{Name: "mankidev", URL: "https://example.invalid/feed.json", Format: feeds.FormatMankidevJSON, Enabled: true},
	}, nil)
	if err := idx.AttachDB(s.DB()); err != nil {
		t.Fatalf("AttachDB after migration failed: %v", err)
	}
	if e, ok := idx.LookupArtist("Legacy AI - Topic", 6); !ok || e.Feed != "mankidev" || e.Score != 9 {
		t.Fatalf("expected migrated feed artist entry, got (%+v, %v)", e, ok)
	}
	if _, ok := idx.LookupChannel("UC0000000000000000000099", 6); !ok {
		t.Fatal("expected migrated feed channel entry")
	}
	a, c := idx.Totals()
	if a != 1 || c != 1 {
		t.Fatalf("expected migrated totals (1, 1), got (%d, %d)", a, c)
	}
}
