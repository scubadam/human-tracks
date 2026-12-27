//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type mockEndpoints struct {
	httpURL  string
	castAddr string
	haURL    string
	haToken  string
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("unable to resolve test file path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", ".."))
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func waitHTTP(t *testing.T, url string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp, err := http.Get(url)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", url)
}

func waitForCondition(t *testing.T, desc string, timeout time.Duration, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", desc)
}

func ensureMockEcosystem(t *testing.T, root string) mockEndpoints {
	t.Helper()
	if envURL := strings.TrimRight(os.Getenv("MOCK_ECOSYSTEM_URL"), "/"); envURL != "" {
		haToken := os.Getenv("MOCK_HA_SESSION")
		if haToken == "" {
			haToken = "mock-ha-session"
		}
		ep := mockEndpoints{
			httpURL:  envURL,
			castAddr: os.Getenv("MOCK_CAST_ADDR"),
			haURL:    os.Getenv("MOCK_HA_URL"),
			haToken:  haToken,
		}
		if ep.castAddr == "" || ep.haURL == "" {
			t.Fatal("MOCK_CAST_ADDR and MOCK_HA_URL must be set when MOCK_ECOSYSTEM_URL is set")
		}
		waitHTTP(t, ep.httpURL+"/healthz", 15*time.Second)
		return ep
	}

	// Standalone local mode: build and spawn cmd/mock-ecosystem on ephemeral loopback ports.
	bin := filepath.Join(t.TempDir(), "mock-ecosystem")
	build := exec.Command("go", "build", "-o", bin, "./cmd/mock-ecosystem")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build mock-ecosystem: %v\n%s", err, out)
	}

	httpAddr := freeAddr(t)
	castAddr := freeAddr(t)
	haAddr := freeAddr(t)
	const haToken = "mock-ha-session"

	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin,
		"--http-addr="+httpAddr,
		"--cast-addr="+castAddr,
		"--ha-addr="+haAddr,
		"--ha-token="+haToken,
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start mock-ecosystem: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})

	ep := mockEndpoints{
		httpURL:  "http://" + httpAddr,
		castAddr: castAddr,
		haURL:    "http://" + haAddr,
		haToken:  haToken,
	}
	waitHTTP(t, ep.httpURL+"/healthz", 10*time.Second)
	return ep
}

func postJSON(t *testing.T, url string, body any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(url, "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("POST %s failed: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		t.Fatalf("POST %s returned HTTP %d", url, resp.StatusCode)
	}
}

func getJSON[T any](t *testing.T, url string) T {
	t.Helper()
	var out T
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s failed: %v", url, err)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode %s: %v", url, err)
	}
	return out
}

func TestLiveEcosystemIntegration(t *testing.T) {
	root := repoRoot(t)
	mock := ensureMockEcosystem(t, root)
	postJSON(t, mock.httpURL+"/mock/reset", map[string]any{})

	htBin := filepath.Join(t.TempDir(), "human-tracks")
	build := exec.Command("go", "build", "-o", htBin, "./cmd/human-tracks")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build human-tracks: %v\n%s", err, out)
	}

	htAddr := freeAddr(t)
	htURL := "http://" + htAddr
	dataDir := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")

	cfgYAML := fmt.Sprintf(`listen: %q
data_dir: %q
policy:
  mode: "conservative"
  default_action: "skip_only"
  min_feed_score: 6
  protect_known_human_homonyms: true
  skip_on_ai_disclosure: true
  collab_policy: "any_blocked"
  max_release_velocity_per_year: 15
  human_cutoff_year: 2023
  skip_dedup_seconds: 15
  max_consecutive_skips: 5
  cooldown_seconds: 60
  disclosure_patterns:
    - "(?i)\\b(fully gen ai|ai[- ]generated|made with suno|made with udio|suno ai|udio ai)\\b"
feeds:
  - name: "mankidev-mock"
    url: %q
    format: "mankidev_json"
    enabled: true
  - name: "soul-over-ai-mock"
    url: %q
    format: "soul_over_ai_json"
    enabled: true
  - name: "aislist-mock"
    url: %q
    format: "aislist_txt"
    enabled: true
providers:
  musicbrainz:
    enabled: true
    base_url: %q
    timeout_ms: 2500
  ytmusic:
    enabled: true
    base_url: %q
    timeout_ms: 2500
  webhook:
    enabled: true
    url: %q
    timeout_ms: 2000
cast:
  enabled: true
  mdns_enabled: false
  static_devices:
    - %q
  only_apps:
    - "YouTube Music"
  poll_interval_seconds: 2
home_assistant:
  enabled: true
  url: %q
  token: %q
  entity_globs:
    - "media_player.*"
  only_apps:
    - "YouTube Music"
privacy:
  keep_history: true
  max_history_entries: 200
  cache_ttl_hours: 24
`,
		htAddr,
		dataDir,
		mock.httpURL+"/feeds/mankidev.json",
		mock.httpURL+"/feeds/soul-over-ai.json",
		mock.httpURL+"/feeds/aislist.txt",
		mock.httpURL,
		mock.httpURL,
		mock.httpURL+"/webhook/verdict",
		mock.castAddr,
		mock.haURL,
		mock.haToken,
	)

	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, htBin, "--config", cfgPath)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start human-tracks: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})

	waitHTTP(t, htURL+"/healthz", 10*time.Second)

	// Wait until both CastV2 watcher and Home Assistant WS watcher connect to mock-ecosystem.
	waitForCondition(t, "Cast and HA watchers connected", 10*time.Second, func() bool {
		st := getJSON[struct {
			CastClients int `json:"cast_clients"`
			HAClients   int `json:"ha_clients"`
		}](t, mock.httpURL+"/healthz")
		return st.CastClients >= 1 && st.HAClients >= 1
	})

	// 1. Trigger feed sync and verify counts loaded from mock-ecosystem.
	postJSON(t, htURL+"/api/v1/feeds/sync", map[string]any{})
	status := getJSON[struct {
		FeedArtists  int `json:"feed_artists"`
		FeedChannels int `json:"feed_channels"`
	}](t, htURL+"/api/v1/status")
	if status.FeedArtists < 3 || status.FeedChannels < 4 {
		t.Fatalf("unexpected synced feed totals: %+v", status)
	}

	// 2. Human homonym "Glass Harbor" (pre-2023 MusicBrainz) must NOT be skipped on Cast.
	postJSON(t, mock.httpURL+"/mock/cast/play", map[string]any{
		"app":              "YouTube Music",
		"artist":           "Glass Harbor",
		"title":            "Real Indie Track",
		"media_session_id": 101,
	})
	waitForCondition(t, "Glass Harbor recorded in history as protected_human_homonym", 8*time.Second, func() bool {
		h := getJSON[struct {
			Entries []struct {
				Artist      string `json:"artist"`
				Verdict     string `json:"verdict"`
				MatchedRule string `json:"matched_rule"`
			} `json:"entries"`
		}](t, htURL+"/api/v1/history?limit=20")
		for _, e := range h.Entries {
			if e.Artist == "Glass Harbor" && e.Verdict == "ALLOW" && e.MatchedRule == "protected_human_homonym" {
				return true
			}
		}
		return false
	})
	if skips := getJSON[struct{ Count int }](t, mock.httpURL+"/mock/cast/skips"); skips.Count != 0 {
		t.Fatalf("expected 0 Cast skips for protected homonym, got %d", skips.Count)
	}

	// 3. Community-blocked "Slop Machine" must trigger Cast QUEUE_UPDATE jump=1.
	postJSON(t, mock.httpURL+"/mock/cast/play", map[string]any{
		"app":              "YouTube Music",
		"artist":           "Slop Machine",
		"title":            "Generated Track",
		"media_session_id": 102,
	})
	waitForCondition(t, "Cast skip count reaches 1", 8*time.Second, func() bool {
		return getJSON[struct{ Count int }](t, mock.httpURL+"/mock/cast/skips").Count == 1
	})

	// 4. Voice-session packed title "Velocity Prompt Bot - Song 24" triggers YTMusic release-farm skip.
	postJSON(t, mock.httpURL+"/mock/cast/play", map[string]any{
		"app":              "YouTube Music",
		"artist":           "",
		"title":            "Velocity Prompt Bot - Song 24",
		"media_session_id": 103,
	})
	waitForCondition(t, "Cast skip count reaches 2", 8*time.Second, func() bool {
		return getJSON[struct{ Count int }](t, mock.httpURL+"/mock/cast/skips").Count == 2
	})

	// 5. Home Assistant event for "Synthetic Choir" triggers media_player.media_next_track.
	postJSON(t, mock.httpURL+"/mock/ha/play", map[string]any{
		"entity_id":     "media_player.kitchen_speaker",
		"friendly_name": "Kitchen Speaker",
		"app_name":      "YouTube Music",
		"artist":        "Synthetic Choir",
		"title":         "Prompted Anthem",
	})
	waitForCondition(t, "Home Assistant skips media_player.kitchen_speaker", 8*time.Second, func() bool {
		res := getJSON[struct {
			Count    int      `json:"count"`
			Entities []string `json:"entities"`
		}](t, mock.httpURL+"/mock/ha/skips")
		for _, eid := range res.Entities {
			if eid == "media_player.kitchen_speaker" {
				return true
			}
		}
		return false
	})

	// 6. Webhook classifier returns SKIP, then allowlist overrides immediately.
	checkAPI := func(artist string) struct {
		Verdict     string `json:"verdict"`
		MatchedRule string `json:"matched_rule"`
	} {
		raw, _ := json.Marshal(map[string]string{"artist": artist, "source": "integration"})
		resp, err := http.Post(htURL+"/api/v1/check", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out struct {
			Verdict     string `json:"verdict"`
			MatchedRule string `json:"matched_rule"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	if vr := checkAPI("Webhook Bot"); vr.Verdict != "SKIP" || vr.MatchedRule != "webhook_verdict" {
		t.Fatalf("expected webhook_verdict SKIP, got %+v", vr)
	}
	postJSON(t, htURL+"/api/v1/lists/allow", map[string]string{"kind": "artist", "value": "Webhook Bot"})
	if vr := checkAPI("Webhook Bot"); vr.Verdict != "ALLOW" || vr.MatchedRule != "user_allowlist" {
		t.Fatalf("expected user_allowlist ALLOW after override, got %+v", vr)
	}
}
