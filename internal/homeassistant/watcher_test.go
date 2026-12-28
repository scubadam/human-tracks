package homeassistant

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/scubadam/human-tracks/internal/config"
	"github.com/scubadam/human-tracks/internal/engine"
	"github.com/scubadam/human-tracks/internal/feeds"
	"github.com/scubadam/human-tracks/internal/store"
)

func TestWatcherAuthAndSkipsAITrack(t *testing.T) {
	serviceCalled := make(chan string, 2)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/websocket" {
			http.NotFound(w, r)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "done")
		ctx := r.Context()

		_ = writeJSON(ctx, conn, map[string]any{"type": "auth_required"})
		var auth map[string]any
		if err := readJSON(ctx, conn, &auth); err != nil {
			return
		}
		if auth["access_token"] != "mock-ha-token" {
			_ = writeJSON(ctx, conn, map[string]any{"type": "auth_invalid"})
			return
		}
		_ = writeJSON(ctx, conn, map[string]any{"type": "auth_ok"})

		for {
			var cmd map[string]any
			if err := readJSON(ctx, conn, &cmd); err != nil {
				return
			}
			switch cmd["type"] {
			case "subscribe_events":
				_ = writeJSON(ctx, conn, map[string]any{"id": cmd["id"], "type": "result", "success": true})
			case "get_states":
				_ = writeJSON(ctx, conn, map[string]any{
					"id":      cmd["id"],
					"type":    "result",
					"success": true,
					"result": []map[string]any{
						{
							"entity_id": "media_player.kitchen_speaker",
							"state":     "playing",
							"attributes": map[string]any{
								"friendly_name": "Kitchen Speaker",
								"app_name":      "YouTube Music",
								"media_artist":  "Real Acoustic Duo",
								"media_title":   "Real Song",
							},
						},
					},
				})
				// Push a live state_changed event playing a blocked AI artist.
				_ = writeJSON(ctx, conn, map[string]any{
					"id":   1,
					"type": "event",
					"event": map[string]any{
						"data": map[string]any{
							"entity_id": "media_player.living_room_speaker",
							"new_state": map[string]any{
								"entity_id": "media_player.living_room_speaker",
								"state":     "playing",
								"attributes": map[string]any{
									"friendly_name": "Living Room Speaker",
									"app_name":      "YouTube Music",
									"media_artist":  "Prompted Slop",
									"media_title":   "Loop 99",
								},
							},
						},
					},
				})
			case "call_service":
				if cmd["domain"] == "media_player" && cmd["service"] == "media_next_track" {
					tgt, _ := cmd["target"].(map[string]any)
					eid, _ := tgt["entity_id"].(string)
					serviceCalled <- eid
				}
			}
		}
	}))
	defer srv.Close()

	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	cfg.Policy.Mode = config.ModeBlocklist
	cfg.HomeAssistant = config.HomeAssistantConfig{
		Enabled:     true,
		URL:         srv.URL,
		Token:       "mock-ha-token",
		EntityGlobs: []string{"media_player.*"},
		OnlyApps:    []string{"YouTube Music"},
	}

	st, err := store.Open(cfg.DataDir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	idx := feeds.NewIndex(nil, nil)
	idx.ReplaceFeed("test", []feeds.Entry{{Name: "Prompted Slop", Score: 10}}, time.Now().UTC())
	eng := engine.New(st, idx, nil, nil, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	watcher := NewWatcher(cfg.HomeAssistant, eng, st, nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		watcher.Start(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	select {
	case eid := <-serviceCalled:
		if eid != "media_player.living_room_speaker" {
			t.Fatalf("expected skip on living_room_speaker, got %q", eid)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for Home Assistant media_next_track call")
	}
}
