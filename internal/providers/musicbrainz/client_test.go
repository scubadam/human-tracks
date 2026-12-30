package musicbrainz

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLookupArtistFindsPre2023FootprintAndLinks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("User-Agent"), "HumanTracks/") {
			t.Errorf("missing polite User-Agent header: %q", r.Header.Get("User-Agent"))
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/ws/2/artist/") && strings.Contains(r.URL.RawQuery, "inc=url-rels"):
			_, _ = w.Write([]byte(`{"relations":[{"url":{"resource":"https://exampleband.bandcamp.com"}}]}`))
		case r.URL.Path == "/ws/2/artist/":
			_, _ = w.Write([]byte(`{"artists":[{"id":"mbid-123","name":"Real Indie Band","score":100,"life-span":{"begin":"2014-05-01"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, 2*time.Second, 0)
	ev, err := c.LookupArtist(context.Background(), "Real Indie Band")
	if err != nil {
		t.Fatalf("LookupArtist error = %v", err)
	}
	if !ev.Found || ev.MBID != "mbid-123" || ev.EarliestYear != 2014 || !ev.HasHumanLinks {
		t.Fatalf("unexpected evidence: %+v", ev)
	}
}

func TestLookupArtistUsesReleaseGroupWhenLifeSpanEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/ws/2/artist/":
			_, _ = w.Write([]byte(`{"artists":[{"id":"mbid-456","name":"Legacy Trio","score":100,"life-span":{}}]}`))
		case r.URL.Path == "/ws/2/release-group":
			_, _ = w.Write([]byte(`{"release-groups":[{"first-release-date":"2019-03-15"},{"first-release-date":"2024-01-01"}]}`))
		case strings.HasPrefix(r.URL.Path, "/ws/2/artist/mbid-456"):
			_, _ = w.Write([]byte(`{"relations":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, 2*time.Second, 0)
	ev, err := c.LookupArtist(context.Background(), "Legacy Trio")
	if err != nil {
		t.Fatalf("LookupArtist error = %v", err)
	}
	if ev.EarliestYear != 2019 {
		t.Errorf("EarliestYear = %d, want 2019", ev.EarliestYear)
	}
}

func TestIsTrustedHumanHostRejectsSpoofedSubstrings(t *testing.T) {
	if !isTrustedHumanHost("https://artist.bandcamp.com/album/test") {
		t.Error("expected subdomain of bandcamp.com trusted")
	}
	if !isTrustedHumanHost("https://discogs.com/artist/123") {
		t.Error("expected discogs.com trusted")
	}
	if !isTrustedHumanHost("https://www.setlist.fm/setlists/example-123.html") {
		t.Error("expected setlist.fm trusted")
	}
	if !isTrustedHumanHost("https://www.songkick.com/artists/123") {
		t.Error("expected songkick.com trusted")
	}
	if !isTrustedHumanHost("https://www.bandsintown.com/a/123") {
		t.Error("expected bandsintown.com trusted")
	}
	if isTrustedHumanHost("https://www.wikidata.org/wiki/Q135207113") {
		t.Error("wikidata.org must NOT be trusted")
	}
	if isTrustedHumanHost("https://en.wikipedia.org/wiki/Example_Band") {
		t.Error("wikipedia.org must NOT be trusted")
	}
	if isTrustedHumanHost("https://evil.example/?ref=bandcamp.com") {
		t.Error("spoofed query string must NOT be trusted")
	}
	if isTrustedHumanHost("https://notbandcamp.com/") {
		t.Error("lookalike domain must NOT be trusted")
	}
}

func TestLookupArtistDetectsAITagsDisambiguationAndPrefersHumanHomonym(t *testing.T) {
	reqs := 0
	var lastDetailQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs++
		q := r.URL.RawQuery
		switch {
		case r.URL.Path == "/ws/2/artist/" && strings.Contains(q, "Synthetic+Sunset"):
			_, _ = w.Write([]byte(`{"artists":[{"id":"mb-ai-1","score":100,"name":"Synthetic Sunset","tags":[{"count":7,"name":"ai"},{"count":5,"name":"ai generated"}]}]}`))
		case r.URL.Path == "/ws/2/artist/" && strings.Contains(q, "Rust+Bot"):
			_, _ = w.Write([]byte(`{"artists":[{"id":"mb-ai-2","score":100,"name":"Rust Bot","disambiguation":"AI artist","tags":[{"count":1,"name":"ai"}]}]}`))
		case r.URL.Path == "/ws/2/artist/" && strings.Contains(q, "Hidden+Bot"):
			_, _ = w.Write([]byte(`{"artists":[{"id":"mb-ai-3","score":100,"name":"Hidden Bot","life-span":{}}]}`))
		case r.URL.Path == "/ws/2/release-group" && strings.Contains(q, "mb-ai-3"):
			_, _ = w.Write([]byte(`{"release-groups":[]}`))
		case r.URL.Path == "/ws/2/artist/mb-ai-3":
			lastDetailQuery = q
			_, _ = w.Write([]byte(`{"tags":[{"count":3,"name":"ai slop"}],"relations":[{"url":{"resource":"https://hiddenbot.bandcamp.com"}}]}`))
		case r.URL.Path == "/ws/2/artist/" && strings.Contains(q, "Wiki+Only"):
			_, _ = w.Write([]byte(`{"artists":[{"id":"mb-wiki","score":100,"name":"Wiki Only","life-span":{}}]}`))
		case r.URL.Path == "/ws/2/release-group" && strings.Contains(q, "mb-wiki"):
			_, _ = w.Write([]byte(`{"release-groups":[]}`))
		case r.URL.Path == "/ws/2/artist/mb-wiki":
			_, _ = w.Write([]byte(`{"tags":[],"relations":[{"url":{"resource":"https://www.wikidata.org/wiki/Q123"}}]}`))
		case r.URL.Path == "/ws/2/artist/" && strings.Contains(q, "Solaris"):
			_, _ = w.Write([]byte(`{"artists":[{"id":"mb-sol-ai","score":100,"name":"Solaris","disambiguation":"AI character","life-span":{"begin":"2025"},"tags":[{"count":2,"name":"ai"}]},{"id":"mb-sol-h","score":100,"name":"Solaris","disambiguation":"rock band","life-span":{"begin":"1998"},"tags":[{"count":2,"name":"rock"}]}]}`))
		case r.URL.Path == "/ws/2/artist/mb-sol-h":
			_, _ = w.Write([]byte(`{"tags":[{"count":2,"name":"rock"}],"relations":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, 2*time.Second, 0)

	// 1. Search AI tags return immediately without secondary lookups.
	ev, err := c.LookupArtist(context.Background(), "Synthetic Sunset")
	if err != nil || !ev.Found || !ev.AITagged || ev.HasHumanLinks || ev.EarliestYear != 0 || reqs != 1 {
		t.Fatalf("unexpected Synthetic Sunset evidence: %+v err=%v reqs=%d", ev, err, reqs)
	}

	// 2. AI disambiguation returns immediately without secondary lookups.
	ev, err = c.LookupArtist(context.Background(), "Rust Bot")
	if err != nil || !ev.Found || !ev.AITagged || reqs != 2 {
		t.Fatalf("unexpected Rust Bot evidence: %+v err=%v reqs=%d", ev, err, reqs)
	}

	// 3. Detail-only AI tag overrides Bandcamp link and requests inc=url-rels+tags.
	ev, err = c.LookupArtist(context.Background(), "Hidden Bot")
	if err != nil || !ev.Found || !ev.AITagged || ev.HasHumanLinks || !strings.Contains(lastDetailQuery, "inc=url-rels+tags") {
		t.Fatalf("unexpected Hidden Bot evidence: %+v err=%v query=%q", ev, err, lastDetailQuery)
	}

	// 4. Wikidata-only undated artist has HasHumanLinks=false and EarliestYear=0.
	ev, err = c.LookupArtist(context.Background(), "Wiki Only")
	if err != nil || !ev.Found || ev.AITagged || ev.HasHumanLinks || ev.EarliestYear != 0 {
		t.Fatalf("unexpected Wiki Only evidence: %+v err=%v", ev, err)
	}

	// 5. Prefers human homonym over AI duplicate.
	ev, err = c.LookupArtist(context.Background(), "Solaris")
	if err != nil || !ev.Found || ev.AITagged || ev.MBID != "mb-sol-h" || ev.EarliestYear != 1998 {
		t.Fatalf("unexpected Solaris evidence: %+v err=%v", ev, err)
	}
}

func TestLookupArtistRetries503And429AndFailsFastOn404(t *testing.T) {
	var busyReqs, rateReqs, missingReqs int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.RawQuery
		switch {
		case strings.Contains(q, "Busy+Band"):
			busyReqs++
			if busyReqs == 1 {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"artists":[{"id":"mb-busy","name":"Busy Band","score":100,"life-span":{"begin":"2010"}}]}`))
		case strings.Contains(q, "Rate+Band"):
			rateReqs++
			if rateReqs == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			_, _ = w.Write([]byte(`{"artists":[{"id":"mb-rate","name":"Rate Band","score":100,"life-span":{"begin":"2011"}}]}`))
		case strings.Contains(q, "Missing+Band"):
			missingReqs++
			w.WriteHeader(http.StatusNotFound)
		default:
			_, _ = w.Write([]byte(`{"relations":[]}`))
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, 2*time.Second, 0)
	c.SetRetryConfig(2, 0)

	ev, err := c.LookupArtist(context.Background(), "Busy Band")
	if err != nil || !ev.Found || ev.EarliestYear != 2010 || busyReqs != 2 {
		t.Fatalf("503 retry failed: ev=%+v err=%v busyReqs=%d", ev, err, busyReqs)
	}

	ev, err = c.LookupArtist(context.Background(), "Rate Band")
	if err != nil || !ev.Found || ev.EarliestYear != 2011 || rateReqs != 2 {
		t.Fatalf("429 retry failed: ev=%+v err=%v rateReqs=%d", ev, err, rateReqs)
	}

	if _, err = c.LookupArtist(context.Background(), "Missing Band"); err == nil || missingReqs != 1 {
		t.Fatalf("expected immediate 404 failure without retry, err=%v missingReqs=%d", err, missingReqs)
	}
}
