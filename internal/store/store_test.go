package store

import (
	"testing"

	"github.com/scubadam/human-tracks/internal/config"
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
	if err := s.ModifyList("block", true, "artist", "ai"); err != nil {
		t.Fatalf("ModifyList short artist error = %v", err)
	}
	if _, ok := s.GetCached("rainbow"); !ok {
		t.Fatal("exact cache invalidation must not evict unrelated 'rainbow' when blocking 'ai'")
	}
	if _, ok := s.GetCached("ai"); ok {
		t.Fatal("expected 'ai' cache entry evicted")
	}

	s.AppendHistory(HistoryEntry{Artist: "Echo Band", Verdict: "ALLOW", Action: "none", MatchedRule: "user_allowlist"})

	// Reopen from disk to verify atomic persistence.
	s2, err := Open(dir, cfg)
	if err != nil {
		t.Fatalf("reopen error = %v", err)
	}
	if len(s2.Lists().AllowArtists) != 1 || s2.Lists().AllowArtists[0] != "Echo Band" {
		t.Fatalf("persisted allow artists mismatch: %+v", s2.Lists().AllowArtists)
	}
	if len(s2.History(10)) != 1 {
		t.Fatalf("expected 1 persisted history item, got %d", len(s2.History(10)))
	}
	if err := s2.ClearHistory(); err != nil {
		t.Fatalf("ClearHistory error = %v", err)
	}
	if len(s2.History(10)) != 0 {
		t.Fatal("expected empty history after clear")
	}
}
