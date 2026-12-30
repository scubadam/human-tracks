package engine

import (
	"context"
	"testing"
	"time"

	"github.com/scubadam/human-tracks/internal/config"
	"github.com/scubadam/human-tracks/internal/feeds"
	"github.com/scubadam/human-tracks/internal/providers/musicbrainz"
	"github.com/scubadam/human-tracks/internal/providers/webhook"
	"github.com/scubadam/human-tracks/internal/providers/ytmusic"
	"github.com/scubadam/human-tracks/internal/store"
)

type stubMB struct {
	results map[string]musicbrainz.HumanEvidence
}

func (s stubMB) LookupArtist(_ context.Context, artist string) (musicbrainz.HumanEvidence, error) {
	return s.results[artist], nil
}

type stubYT struct {
	results map[string]ytmusic.ChannelMetadata
}

func (s stubYT) LookupArtist(_ context.Context, artist string) (ytmusic.ChannelMetadata, error) {
	return s.results[artist], nil
}

type stubWH struct {
	res webhook.Response
}

func (s stubWH) Check(_ context.Context, _ webhook.Request) (webhook.Response, error) {
	return s.res, nil
}

func newTestEngine(t *testing.T, mb MusicBrainzLookup, yt YTMusicLookup, wh WebhookLookup) (*Engine, *store.Store, *feeds.Index) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	st, err := store.Open(cfg.DataDir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	idx := feeds.NewIndex(nil, nil)
	return New(st, idx, mb, yt, wh), st, idx
}

func TestVerdictPrecedenceAndHomonymProtection(t *testing.T) {
	mb := stubMB{
		results: map[string]musicbrainz.HumanEvidence{
			"Glass Harbor": {Found: true, MBID: "mbid-gh", EarliestYear: 2012, HasHumanLinks: true},
			"Indie Debut":  {Found: true, MBID: "mbid-id", EarliestYear: 2020},
		},
	}
	yt := stubYT{
		results: map[string]ytmusic.ChannelMetadata{
			"Glass Harbor": {ChannelID: "UCHUMAN000000000000001"},
			"Velocity Bot": {ChannelID: "UCBOT00000000000000001", ReleaseCount: 28, EarliestReleaseYear: 2025},
		},
	}

	eng, st, idx := newTestEngine(t, mb, yt, nil)
	idx.ReplaceFeed("test-feed", []feeds.Entry{
		{Name: "Glass Harbor", ChannelID: "UCAIFARM00000000000001", Score: 10},
		{Name: "Pure AI Farm", ChannelID: "UCAIFARM00000000000002", Score: 10},
	}, time.Now().UTC())

	// 1. Pre-2023 human homonym protected when only name collides.
	res := eng.Check(context.Background(), TrackInput{Artist: "Glass Harbor", Title: "Ocean Song"})
	if res.Verdict != VerdictAllow || res.MatchedRule != "protected_human_homonym" {
		t.Fatalf("expected protected_human_homonym ALLOW, got %+v", res)
	}

	// 2. Exact channel ID hit bypasses homonym protection and skips!
	res = eng.Check(context.Background(), TrackInput{Artist: "Glass Harbor", ChannelID: "UCAIFARM00000000000001"})
	if res.Verdict != VerdictSkip || res.MatchedRule != "community_blocklist_channel" {
		t.Fatalf("expected exact channel SKIP, got %+v", res)
	}

	// 3. Explicit AI disclosure tag skips immediately.
	res = eng.Check(context.Background(), TrackInput{Artist: "Unknown", Title: "Track (Made with Suno)"})
	if res.Verdict != VerdictSkip || res.MatchedRule != "ai_disclosure_tag" {
		t.Fatalf("expected ai_disclosure_tag SKIP, got %+v", res)
	}

	// 4. Synthetic release-farm heuristic skips when no MusicBrainz footprint exists.
	res = eng.Check(context.Background(), TrackInput{Artist: "Velocity Bot", Title: "Neon Loop 28"})
	if res.Verdict != VerdictSkip || res.MatchedRule != "heuristic_release_farm" {
		t.Fatalf("expected heuristic_release_farm SKIP, got %+v", res)
	}

	// 5. User allowlist overrides even community blocklist channel matches.
	if err := st.ModifyList("allow", true, "artist", "Pure AI Farm"); err != nil {
		t.Fatal(err)
	}
	res = eng.Check(context.Background(), TrackInput{Artist: "Pure AI Farm", ChannelID: "UCAIFARM00000000000002"})
	if res.Verdict != VerdictAllow || res.MatchedRule != "user_allowlist" {
		t.Fatalf("expected user_allowlist ALLOW override, got %+v", res)
	}

	// 6. Strict mode skips unlisted unknown artists; conservative allows them.
	res = eng.Check(context.Background(), TrackInput{Artist: "Brand New Bedroom Artist"})
	if res.Verdict != VerdictAllow {
		t.Fatalf("conservative mode should ALLOW unknown artist, got %+v", res)
	}
	pol := st.Policy()
	pol.Mode = config.ModeStrict
	if err := st.SetPolicy(pol); err != nil {
		t.Fatal(err)
	}
	res = eng.Check(context.Background(), TrackInput{Artist: "Brand New Bedroom Artist"})
	if res.Verdict != VerdictSkip || res.MatchedRule != "strict_unverified_artist" {
		t.Fatalf("strict mode should SKIP unverified artist, got %+v", res)
	}
	res = eng.Check(context.Background(), TrackInput{Artist: "Indie Debut"})
	if res.Verdict != VerdictAllow || res.MatchedRule != "verified_human_footprint" {
		t.Fatalf("strict mode should ALLOW MusicBrainz-verified artist, got %+v", res)
	}
}

func TestWebhookAndCollabPolicies(t *testing.T) {
	eng, st, idx := newTestEngine(t, nil, nil, stubWH{res: webhook.Response{Verdict: "skip", Reason: "classifier hit"}})
	res := eng.Check(context.Background(), TrackInput{Artist: "Mystery Project"})
	if res.Verdict != VerdictSkip || res.MatchedRule != "webhook_verdict" {
		t.Fatalf("expected webhook_verdict SKIP, got %+v", res)
	}

	idx.ReplaceFeed("f", []feeds.Entry{{Name: "Blocked Guest", Score: 10}}, time.Now().UTC())
	// Default any_blocked skips collab.
	res = eng.Check(context.Background(), TrackInput{Artist: "Real Lead feat. Blocked Guest"})
	if res.Verdict != VerdictSkip {
		t.Fatalf("any_blocked should skip collab with blocked guest, got %+v", res)
	}
	pol := st.Policy()
	pol.CollabPolicy = config.CollabPolicyPrimaryOnly
	pol.Mode = config.ModeBlocklist
	_ = st.SetPolicy(pol)
	res = eng.Check(context.Background(), TrackInput{Artist: "Real Lead feat. Blocked Guest"})
	if res.Verdict != VerdictAllow {
		t.Fatalf("primary_only should allow when lead is not blocked, got %+v", res)
	}
}

func TestSkipGuardDedupAndCircuitBreaker(t *testing.T) {
	g := NewSkipGuard()
	now := time.Unix(1000, 0)
	g.nowFn = func() time.Time { return now }

	if ok, r := g.AllowSkip("speaker-1", "ai1:song1", 15, 3, 60); !ok || r != "ok" {
		t.Fatalf("first skip should pass, got (%v, %q)", ok, r)
	}
	// Duplicate within dedup window.
	if ok, r := g.AllowSkip("speaker-1", "ai1:song1", 15, 3, 60); ok || r != "duplicate_track_dedup" {
		t.Fatalf("duplicate skip should be blocked, got (%v, %q)", ok, r)
	}
	now = now.Add(5 * time.Second)
	if ok, _ := g.AllowSkip("speaker-1", "ai2:song2", 15, 3, 60); !ok {
		t.Fatal("second distinct skip should pass")
	}
	now = now.Add(5 * time.Second)
	if ok, _ := g.AllowSkip("speaker-1", "ai3:song3", 15, 3, 60); !ok {
		t.Fatal("third distinct skip should pass")
	}
	now = now.Add(5 * time.Second)
	if ok, r := g.AllowSkip("speaker-1", "ai4:song4", 15, 3, 60); ok || r != "circuit_breaker_triggered" {
		t.Fatalf("fourth rapid skip should trip circuit breaker, got (%v, %q)", ok, r)
	}
	now = now.Add(10 * time.Second)
	if ok, r := g.AllowSkip("speaker-1", "ai5:song5", 15, 3, 60); ok || r != "cooldown_active" {
		t.Fatalf("skip during cooldown should be blocked, got (%v, %q)", ok, r)
	}
	now = now.Add(60 * time.Second)
	if ok, _ := g.AllowSkip("speaker-1", "ai5:song5", 15, 3, 60); !ok {
		t.Fatal("skip after cooldown expiry should resume")
	}
}

func TestAITaggedMusicBrainzEvidenceNeverVerifiesHuman(t *testing.T) {
	mb := stubMB{
		results: map[string]musicbrainz.HumanEvidence{
			"Synthetic Sunset": {Found: true, MBID: "mb-ai-1", EarliestYear: 2015, HasHumanLinks: true, AITagged: true},
		},
	}
	eng, st, idx := newTestEngine(t, mb, nil, nil)
	idx.ReplaceFeed("test-feed", []feeds.Entry{
		{Name: "Synthetic Sunset", Score: 10},
	}, time.Now().UTC())

	// Blocklist collision must NOT trigger protected_human_homonym when AITagged is true.
	res := eng.Check(context.Background(), TrackInput{Artist: "Synthetic Sunset", Title: "Song"})
	if res.Verdict != VerdictSkip || res.MatchedRule != "community_blocklist_artist" {
		t.Fatalf("expected community_blocklist_artist SKIP for AI-tagged artist, got %+v", res)
	}

	// Unlisted in strict mode must NOT trigger verified_human_footprint when AITagged is true.
	idx.ReplaceFeed("test-feed", nil, time.Now().UTC())
	pol := st.Policy()
	pol.Mode = config.ModeStrict
	if err := st.SetPolicy(pol); err != nil {
		t.Fatal(err)
	}
	res = eng.Check(context.Background(), TrackInput{Artist: "Synthetic Sunset", Title: "Song 2"})
	if res.Verdict != VerdictSkip || res.MatchedRule != "strict_unverified_artist" {
		t.Fatalf("expected strict_unverified_artist SKIP for AI-tagged artist, got %+v", res)
	}
}
