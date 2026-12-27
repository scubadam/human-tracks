package ytmusic

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLookupArtistParsesChannelReleasesAndDisclosure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/youtubei/v1/search":
			_, _ = w.Write([]byte(`{
				"contents": {
					"items": [{
						"title": {"runs": [{"text": "Prompted Echo"}]},
						"navigationEndpoint": {"browseEndpoint": {"browseId": "UC1234567890abcdef"}}
					}]
				}
			}`))
		case "/youtubei/v1/browse":
			_, _ = w.Write([]byte(`{
				"header": {
					"musicImmersiveHeaderRenderer": {
						"description": {"runs": [{"text": "All songs made with Suno AI every day."}]}
					}
				},
				"metadata": {
					"canonicalChannelUrl": "https://music.youtube.com/@promptedecho"
				},
				"sections": [{
					"musicCarouselShelfRenderer": {
						"contents": [
							{"musicTwoRowItemRenderer": {"subtitle": {"runs": [{"text": "Single • 2025"}]}}},
							{"musicTwoRowItemRenderer": {"subtitle": {"runs": [{"text": "Album • 2026"}]}}}
						]
					}
				}]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, 2*time.Second)
	meta, err := c.LookupArtist(context.Background(), "Prompted Echo")
	if err != nil {
		t.Fatalf("LookupArtist error = %v", err)
	}
	if meta.ChannelID != "UC1234567890abcdef" {
		t.Errorf("ChannelID = %q", meta.ChannelID)
	}
	if meta.Handle != "@promptedecho" {
		t.Errorf("Handle = %q", meta.Handle)
	}
	if !meta.HasAIDisclosure {
		t.Errorf("expected HasAIDisclosure = true")
	}
	if meta.ReleaseCount != 2 || meta.EarliestReleaseYear != 2025 {
		t.Errorf("unexpected release stats: %+v", meta)
	}
}

func TestLookupArtistGracefullyDegradesOnUnexpectedJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"unexpected": true}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, 2*time.Second)
	meta, err := c.LookupArtist(context.Background(), "Anything")
	if err != nil {
		t.Fatalf("expected graceful degradation, got error %v", err)
	}
	if meta.ChannelID != "" {
		t.Errorf("expected empty ChannelID, got %q", meta.ChannelID)
	}
}
