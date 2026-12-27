package normalize

import (
	"reflect"
	"testing"
)

func TestArtistKey(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"  Radiohead  ", "radiohead"},
		{"Some Band - Topic", "some band"},
		{"Some Band  -  TOPIC ", "some band"},
		{"@SyntheticBeatFarm", "syntheticbeatfarm"},
		{"Café\t\n del   Mar", "café del mar"},
		{"", ""},
		{"   ", ""},
	}
	for _, tc := range tests {
		if got := ArtistKey(tc.in); got != tc.want {
			t.Errorf("ArtistKey(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSplitArtists(t *testing.T) {
	tests := []struct {
		name      string
		rawArtist string
		rawTitle  string
		rawSub    string
		wantPrim  string
		wantAll   []string
		wantTitle string
	}{
		{
			name:      "standard feat and comma",
			rawArtist: "Alice, Bob feat. Charlie",
			rawTitle:  "Track One",
			wantPrim:  "Alice",
			wantAll:   []string{"Alice", "Bob", "Charlie"},
			wantTitle: "Track One",
		},
		{
			name:      "topic suffix with ampersand",
			rawArtist: "Daft Punk & Pharrell Williams - Topic",
			rawTitle:  "Example Song",
			wantPrim:  "Daft Punk",
			wantAll:   []string{"Daft Punk", "Pharrell Williams"},
			wantTitle: "Example Song",
		},
		{
			name:      "voice cast fallback from subtitle bullet",
			rawArtist: "",
			rawTitle:  "Night Drive",
			rawSub:    "Synth Echo • Neon Horizon",
			wantPrim:  "Synth Echo",
			wantAll:   []string{"Synth Echo"},
			wantTitle: "Night Drive",
		},
		{
			name:      "voice cast fallback from subtitle dash",
			rawArtist: "",
			rawTitle:  "Morning Light",
			rawSub:    "Indie Duo - First Album",
			wantPrim:  "Indie Duo",
			wantAll:   []string{"Indie Duo"},
			wantTitle: "Morning Light",
		},
		{
			name:      "voice cast fallback from title dash",
			rawArtist: "",
			rawTitle:  "Fake AI Band - Generated Song",
			rawSub:    "",
			wantPrim:  "Fake AI Band",
			wantAll:   []string{"Fake AI Band"},
			wantTitle: "Generated Song",
		},
		{
			name:      "deduplicates repeated artist names",
			rawArtist: "Echo, echo ft. ECHO - Topic",
			rawTitle:  "Loop",
			wantPrim:  "Echo",
			wantAll:   []string{"Echo"},
			wantTitle: "Loop",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			prim, all, title := SplitArtists(tc.rawArtist, tc.rawTitle, tc.rawSub)
			if prim != tc.wantPrim {
				t.Errorf("primary = %q, want %q", prim, tc.wantPrim)
			}
			if !reflect.DeepEqual(all, tc.wantAll) {
				t.Errorf("all = %v, want %v", all, tc.wantAll)
			}
			if title != tc.wantTitle {
				t.Errorf("title = %q, want %q", title, tc.wantTitle)
			}
		})
	}
}
