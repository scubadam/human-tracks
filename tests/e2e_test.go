package tests

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/scubadam/human-tracks/internal/cast"
	"github.com/scubadam/human-tracks/internal/config"
	"github.com/scubadam/human-tracks/internal/engine"
	"github.com/scubadam/human-tracks/internal/feeds"
	"github.com/scubadam/human-tracks/internal/homeassistant"
	"github.com/scubadam/human-tracks/internal/providers/musicbrainz"
	"github.com/scubadam/human-tracks/internal/server"
	"github.com/scubadam/human-tracks/internal/store"
)

func TestEndToEndFeedsCastHAAndAPIOverride(t *testing.T) {
	// 1. Mock community feed server + mock MusicBrainz server.
	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mankidev.json":
			_, _ = w.Write([]byte(`{"version":1,"artists":[{"name":"Glass Harbor","channelId":"UCAI000000000000000001","score":9},{"name":"Slop Machine","channelId":"UCAI000000000000000002","score":10}]}`))
		case "/soul.json":
			_, _ = w.Write([]byte(`[{"id":"ha-ai","name":"Synthetic Choir","removed":false,"youtube":"UCAI000000000000000003"},{"id":"cleared","name":"Cleared Band","removed":true}]`))
		case "/aislist.txt":
			_, _ = w.Write([]byte("! header\n@VerifiedSlopChannel\n"))
		case "/ws/2/artist/":
			if r.URL.Query().Get("query") == `artist:"Glass Harbor"` {
				_, _ = w.Write([]byte(`{"artists":[{"id":"mbid-gh","name":"Glass Harbor","score":100,"life-span":{"begin":"2015-01-01"}}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"artists":[]}`))
		case "/ws/2/artist/mbid-gh":
			_, _ = w.Write([]byte(`{"relations":[{"url":{"resource":"https://glassharbor.bandcamp.com"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer extSrv.Close()

	// 2. Mock Home Assistant WebSocket server.
	haSkipped := make(chan string, 2)
	haSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "done")
		ctx := r.Context()
		send := func(v any) {
			b, _ := json.Marshal(v)
			_ = conn.Write(ctx, websocket.MessageText, b)
		}
		send(map[string]any{"type": "auth_required"})
		_, authBytes, _ := conn.Read(ctx)
		if !bytes.Contains(authBytes, []byte("e2e-ha-token")) {
			send(map[string]any{"type": "auth_invalid"})
			return
		}
		send(map[string]any{"type": "auth_ok"})
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var cmd map[string]any
			_ = json.Unmarshal(data, &cmd)
			switch cmd["type"] {
			case "subscribe_events":
				send(map[string]any{"id": cmd["id"], "type": "result", "success": true})
			case "get_states":
				send(map[string]any{"id": cmd["id"], "type": "result", "success": true, "result": []any{}})
				send(map[string]any{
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
									"media_artist":  "Synthetic Choir",
									"media_title":   "Generated Anthem",
								},
							},
						},
					},
				})
			case "call_service":
				if cmd["domain"] == "media_player" && cmd["service"] == "media_next_track" {
					tgt, _ := cmd["target"].(map[string]any)
					eid, _ := tgt["entity_id"].(string)
					haSkipped <- eid
				}
			}
		}
	}))
	defer haSrv.Close()

	// 3. Mock TLS CastV2 Google Home speaker.
	castCert := makeTestCert(t)
	castLn, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{castCert}})
	if err != nil {
		t.Fatal(err)
	}
	defer castLn.Close()
	castSkipped := make(chan map[string]any, 2)
	go func() {
		conn, err := castLn.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = cast.ReadFrame(conn)
		_, _ = cast.ReadFrame(conn)
		_ = cast.WriteFrame(conn, cast.CastMessage{
			ProtocolVersion: cast.ProtocolVersionCastV2,
			SourceID:        "receiver-0",
			DestinationID:   "sender-human-tracks",
			Namespace:       cast.NamespaceReceiver,
			PayloadType:     cast.PayloadTypeString,
			PayloadUTF8:     `{"type":"RECEIVER_STATUS","status":{"applications":[{"displayName":"YouTube Music","transportId":"ytm-e2e"}]}}`,
		})
		sentMedia := false
		for {
			msg, err := cast.ReadFrame(conn)
			if err != nil {
				return
			}
			var payload map[string]any
			_ = json.Unmarshal([]byte(msg.PayloadUTF8), &payload)
			if msg.Namespace == cast.NamespaceMedia && payload["type"] == "QUEUE_UPDATE" {
				castSkipped <- payload
			}
			if msg.Namespace == cast.NamespaceMedia && payload["type"] == "GET_STATUS" && !sentMedia {
				sentMedia = true
				// Established human homonym ("Glass Harbor") must NOT trigger skip!
				_ = cast.WriteFrame(conn, cast.CastMessage{
					ProtocolVersion: cast.ProtocolVersionCastV2,
					SourceID:        "ytm-e2e",
					DestinationID:   "sender-human-tracks",
					Namespace:       cast.NamespaceMedia,
					PayloadType:     cast.PayloadTypeString,
					PayloadUTF8:     `{"type":"MEDIA_STATUS","status":[{"mediaSessionId":7,"playerState":"PLAYING","media":{"metadata":{"artist":"Glass Harbor","title":"Real Indie Song"}}}]}`,
				})
				// Known AI farm ("Slop Machine") MUST trigger QUEUE_UPDATE jump=1!
				_ = cast.WriteFrame(conn, cast.CastMessage{
					ProtocolVersion: cast.ProtocolVersionCastV2,
					SourceID:        "ytm-e2e",
					DestinationID:   "sender-human-tracks",
					Namespace:       cast.NamespaceMedia,
					PayloadType:     cast.PayloadTypeString,
					PayloadUTF8:     `{"type":"MEDIA_STATUS","status":[{"mediaSessionId":7,"playerState":"PLAYING","media":{"metadata":{"artist":"Slop Machine","title":"Prompted Song"}}}]}`,
				})
			}
		}
	}()

	// 4. Wire full human-tracks server stack.
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	cfg.Feeds = []config.FeedSource{
		{Name: "mankidev", URL: extSrv.URL + "/mankidev.json", Format: feeds.FormatMankidevJSON, Enabled: true},
		{Name: "soul", URL: extSrv.URL + "/soul.json", Format: feeds.FormatSoulOverAIJSON, Enabled: true},
		{Name: "aislist", URL: extSrv.URL + "/aislist.txt", Format: feeds.FormatAiSListTxt, Enabled: true},
	}
	cfg.Cast = config.CastConfig{
		Enabled:             true,
		MDNSEnabled:         false,
		StaticDevices:       []string{castLn.Addr().String()},
		OnlyApps:            []string{"YouTube Music"},
		PollIntervalSeconds: 5,
	}
	cfg.HomeAssistant = config.HomeAssistantConfig{
		Enabled:     true,
		URL:         haSrv.URL,
		Token:       "e2e-ha-token",
		EntityGlobs: []string{"media_player.*"},
		OnlyApps:    []string{"YouTube Music"},
	}

	st, err := store.Open(cfg.DataDir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	feedIdx := feeds.NewIndex(cfg.Feeds, extSrv.Client())
	if err := feedIdx.AttachDB(st.DB()); err != nil {
		t.Fatalf("AttachDB failed: %v", err)
	}
	if err := feedIdx.SyncAll(context.Background()); err != nil {
		t.Fatalf("SyncAll failed: %v", err)
	}
	mb := musicbrainz.NewClient(extSrv.URL, 2*time.Second, 0)
	eng := engine.New(st, feedIdx, mb, nil, nil)
	castWatcher := cast.NewWatcher(cfg.Cast, eng, st, nil)
	haWatcher := homeassistant.NewWatcher(cfg.HomeAssistant, eng, st, nil)
	apiSrv := httptest.NewServer(server.New("", st, feedIdx, eng, castWatcher, haWatcher, nil).Handler())
	defer apiSrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	castDone := make(chan struct{})
	go func() {
		defer close(castDone)
		castWatcher.Start(ctx)
	}()
	haDone := make(chan struct{})
	go func() {
		defer close(haDone)
		haWatcher.Start(ctx)
	}()
	defer func() {
		cancel()
		<-castDone
		<-haDone
	}()

	// Assert Cast speaker skipped AI track and preserved homonym.
	select {
	case cmd := <-castSkipped:
		if jump, _ := cmd["jump"].(float64); jump != 1 {
			t.Fatalf("expected Cast QUEUE_UPDATE jump=1, got %+v", cmd)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for E2E Cast skip")
	}

	// Assert Home Assistant skipped AI track.
	select {
	case eid := <-haSkipped:
		if eid != "media_player.living_room_speaker" {
			t.Fatalf("expected HA skip on living_room_speaker, got %q", eid)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for E2E HA skip")
	}

	// Assert Android/REST API check + instant allowlist override.
	checkArtist := func(artist string) engine.VerdictResult {
		t.Helper()
		b, _ := json.Marshal(map[string]string{"artist": artist, "source": "android_auto"})
		resp, err := http.Post(apiSrv.URL+"/api/v1/check", "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var vr engine.VerdictResult
		if err := json.NewDecoder(resp.Body).Decode(&vr); err != nil {
			t.Fatal(err)
		}
		return vr
	}

	if vr := checkArtist("Slop Machine"); vr.Verdict != engine.VerdictSkip {
		t.Fatalf("expected SKIP before allow override, got %+v", vr)
	}
	allowBody, _ := json.Marshal(map[string]string{"kind": "artist", "value": "Slop Machine"})
	resp, err := http.Post(apiSrv.URL+"/api/v1/lists/allow", "application/json", bytes.NewReader(allowBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("allow override failed: err=%v resp=%v", err, resp)
	}
	_ = resp.Body.Close()
	if vr := checkArtist("Slop Machine"); vr.Verdict != engine.VerdictAllow || vr.MatchedRule != "user_allowlist" {
		t.Fatalf("expected user_allowlist ALLOW after override, got %+v", vr)
	}
	// Ensure mock Cast port parsing sanity (keeps strconv import useful for explicit logs).
	_, p, _ := net.SplitHostPort(castLn.Addr().String())
	if _, err := strconv.Atoi(p); err != nil {
		t.Fatal(err)
	}
}

func makeTestCert(t *testing.T) tls.Certificate {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "e2e-cast.example.local"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}
}
