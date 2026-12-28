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
	if isTrustedHumanHost("https://evil.example/?ref=bandcamp.com") {
		t.Error("spoofed query string must NOT be trusted")
	}
	if isTrustedHumanHost("https://notbandcamp.com/") {
		t.Error("lookalike domain must NOT be trusted")
	}
}
