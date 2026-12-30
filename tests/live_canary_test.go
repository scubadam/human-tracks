//go:build live

package tests

import (
	"context"
	"testing"
	"time"

	"github.com/scubadam/human-tracks/internal/config"
	"github.com/scubadam/human-tracks/internal/engine"
	"github.com/scubadam/human-tracks/internal/feeds"
	"github.com/scubadam/human-tracks/internal/providers/musicbrainz"
	"github.com/scubadam/human-tracks/internal/store"
)

func TestLiveUpstreamCanary(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	st, err := store.Open(cfg.DataDir, cfg)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	idx := feeds.NewIndex(cfg.Feeds, nil)
	if err := idx.AttachDB(st.DB()); err != nil {
		t.Fatalf("attach db: %v", err)
	}
	if err := idx.SyncAll(ctx); err != nil {
		t.Fatalf("SyncAll live feeds failed: %v", err)
	}

	minCounts := map[string]int{
		"mankidev-aimusic": 100,
		"soul-over-ai":     100,
		"aislist":          1000,
	}
	for _, stFeed := range idx.Statuses() {
		wantMin, ok := minCounts[stFeed.Name]
		if !ok {
			continue
		}
		if stFeed.LastError != "" {
			t.Fatalf("live feed %s reported error: %s", stFeed.Name, stFeed.LastError)
		}
		if stFeed.EntryCount < wantMin {
			t.Fatalf("live feed %s entry count = %d, want >= %d", stFeed.Name, stFeed.EntryCount, wantMin)
		}
		t.Logf("live feed %s OK: %d entries", stFeed.Name, stFeed.EntryCount)
	}

	if _, hit := idx.LookupArtist("The Velvet Sundown", 6); !hit {
		t.Fatalf("expected 'The Velvet Sundown' in live community blocklists")
	}

	mb := musicbrainz.NewClient("https://musicbrainz.org", 10*time.Second, 1500*time.Millisecond)
	mb.SetRetryConfig(8, 2000*time.Millisecond)
	eng := engine.New(st, idx, mb, nil, nil)

	// 1. Viral AI acts must never verify as human and must skip against live blocklists & strict mode.
	for _, aiArtist := range []string{"The Velvet Sundown", "Breaking Rust", "Xania Monet"} {
		ev, err := mb.LookupArtist(ctx, aiArtist)
		if err != nil {
			t.Fatalf("MusicBrainz LookupArtist(%q) failed: %v", aiArtist, err)
		}
		looksHuman := !ev.AITagged && ((ev.EarliestYear > 0 && ev.EarliestYear < 2023) || ev.HasHumanLinks)
		if looksHuman {
			t.Fatalf("AI canary %q falsely looked human: %+v", aiArtist, ev)
		}
		t.Logf("AI canary %q OK: %+v", aiArtist, ev)

		// Pass the live evidence through a single-result memo so we don't triple-hit MusicBrainz search-shed.
		memoMB := staticMBLookup{ev: ev}
		memoEng := engine.New(st, idx, memoMB, nil, nil)

		pol := st.Policy()
		pol.Mode = config.ModeConservative
		_ = st.SetPolicy(pol)
		res := memoEng.Check(ctx, engine.TrackInput{Artist: aiArtist, Title: "Canary Track"})
		if res.Verdict != engine.VerdictSkip || res.MatchedRule == "protected_human_homonym" {
			t.Fatalf("AI canary %q conservative verdict = %+v, want SKIP (not protected_human_homonym)", aiArtist, res)
		}

		pol.Mode = config.ModeStrict
		_ = st.SetPolicy(pol)
		strictRes := memoEng.Check(ctx, engine.TrackInput{Artist: aiArtist, Title: "Canary Strict"})
		if strictRes.Verdict != engine.VerdictSkip {
			t.Fatalf("AI canary %q strict verdict = %+v, want SKIP", aiArtist, strictRes)
		}
	}

	// 2. Pre-2023 human acts must verify via pre-2023 history and ALLOW in strict mode.
	pol := st.Policy()
	pol.Mode = config.ModeStrict
	_ = st.SetPolicy(pol)
	for _, humanArtist := range []string{"Portishead", "Morcheeba"} {
		ev, err := mb.LookupArtist(ctx, humanArtist)
		if err != nil {
			t.Fatalf("MusicBrainz LookupArtist(%q) failed: %v", humanArtist, err)
		}
		if !ev.Found || ev.AITagged || ev.EarliestYear <= 0 || ev.EarliestYear >= 2023 {
			t.Fatalf("pre-2023 human canary %q unexpected evidence: %+v", humanArtist, ev)
		}
		memoEng := engine.New(st, idx, staticMBLookup{ev: ev}, nil, nil)
		res := memoEng.Check(ctx, engine.TrackInput{Artist: humanArtist, Title: "Canary Track"})
		if res.Verdict != engine.VerdictAllow || res.MatchedRule != "verified_human_footprint" {
			t.Fatalf("pre-2023 human canary %q strict verdict = %+v, want ALLOW verified_human_footprint", humanArtist, res)
		}
		t.Logf("pre-2023 human canary %q OK: %+v", humanArtist, ev)
	}

	// 3. Modern >=2023 human act must verify via trusted music platform links and ALLOW in strict mode.
	katseyeEv, err := mb.LookupArtist(ctx, "KATSEYE")
	if err != nil {
		t.Fatalf("MusicBrainz LookupArtist(KATSEYE) failed: %v", err)
	}
	if !katseyeEv.Found || katseyeEv.AITagged || !katseyeEv.HasHumanLinks {
		t.Fatalf("modern human canary KATSEYE unexpected evidence: %+v", katseyeEv)
	}
	katseyeRes := engine.New(st, idx, staticMBLookup{ev: katseyeEv}, nil, nil).Check(ctx, engine.TrackInput{Artist: "KATSEYE", Title: "Touch"})
	if katseyeRes.Verdict != engine.VerdictAllow || katseyeRes.MatchedRule != "verified_human_footprint" {
		t.Fatalf("modern human canary KATSEYE strict verdict = %+v, want ALLOW verified_human_footprint", katseyeRes)
	}
	t.Logf("modern human canary KATSEYE OK: %+v", katseyeEv)
	_ = eng
}

type staticMBLookup struct {
	ev musicbrainz.HumanEvidence
}

func (s staticMBLookup) LookupArtist(_ context.Context, _ string) (musicbrainz.HumanEvidence, error) {
	return s.ev, nil
}
