package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"flag"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/scubadam/human-tracks/internal/cast"
)

const castTransportID = "ytm-mock-session"

type castPlayReq struct {
	App            string `json:"app"`
	Artist         string `json:"artist"`
	Title          string `json:"title"`
	Subtitle       string `json:"subtitle"`
	MediaSessionID int64  `json:"media_session_id"`
}

type castSkipEvent struct {
	Timestamp      time.Time      `json:"timestamp"`
	MediaSessionID int64          `json:"media_session_id"`
	Jump           int            `json:"jump"`
	Raw            map[string]any `json:"raw"`
}

type castConn struct {
	conn    net.Conn
	writeMu sync.Mutex
}

func (c *castConn) send(msg cast.CastMessage) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return cast.WriteFrame(c.conn, msg)
}

type haPlayReq struct {
	EntityID     string `json:"entity_id"`
	FriendlyName string `json:"friendly_name"`
	AppName      string `json:"app_name"`
	Artist       string `json:"artist"`
	Title        string `json:"title"`
}

type haConn struct {
	conn    *websocket.Conn
	writeMu sync.Mutex
}

func (c *haConn) sendJSON(ctx context.Context, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.conn.Write(ctx, websocket.MessageText, raw)
}

type mockState struct {
	mu          sync.Mutex
	haToken     string
	castCurrent *castPlayReq
	castClients map[*castConn]struct{}
	castSkips   []castSkipEvent
	haClients   map[*haConn]struct{}
	haSkips     []string
}

func newMockState(haToken string) *mockState {
	return &mockState{
		haToken:     haToken,
		castClients: make(map[*castConn]struct{}),
		haClients:   make(map[*haConn]struct{}),
	}
}

func (m *mockState) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.castCurrent = nil
	m.castSkips = nil
	m.haSkips = nil
}

func (m *mockState) status() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return map[string]any{
		"status":       "ok",
		"cast_clients": len(m.castClients),
		"ha_clients":   len(m.haClients),
		"cast_skips":   len(m.castSkips),
		"ha_skips":     len(m.haSkips),
	}
}

func (m *mockState) broadcastCast(req castPlayReq) {
	if req.App == "" {
		req.App = "YouTube Music"
	}
	if req.MediaSessionID == 0 {
		req.MediaSessionID = 101
	}
	m.mu.Lock()
	cp := req
	m.castCurrent = &cp
	clients := make([]*castConn, 0, len(m.castClients))
	for c := range m.castClients {
		clients = append(clients, c)
	}
	m.mu.Unlock()

	rsMsg := buildReceiverStatus(req.App)
	msMsg := buildMediaStatus(req)
	for _, c := range clients {
		_ = c.send(rsMsg)
		_ = c.send(msMsg)
	}
}

func (m *mockState) broadcastHA(ctx context.Context, req haPlayReq) {
	if req.EntityID == "" {
		req.EntityID = "media_player.living_room_speaker"
	}
	if req.FriendlyName == "" {
		req.FriendlyName = req.EntityID
	}
	if req.AppName == "" {
		req.AppName = "YouTube Music"
	}
	m.mu.Lock()
	clients := make([]*haConn, 0, len(m.haClients))
	for c := range m.haClients {
		clients = append(clients, c)
	}
	m.mu.Unlock()

	event := map[string]any{
		"type": "event",
		"event": map[string]any{
			"event_type": "state_changed",
			"data": map[string]any{
				"entity_id": req.EntityID,
				"new_state": map[string]any{
					"entity_id": req.EntityID,
					"state":     "playing",
					"attributes": map[string]any{
						"friendly_name": req.FriendlyName,
						"app_name":      req.AppName,
						"media_artist":  req.Artist,
						"media_title":   req.Title,
					},
				},
			},
		},
	}
	for _, c := range clients {
		_ = c.sendJSON(ctx, event)
	}
}

func buildReceiverStatus(app string) cast.CastMessage {
	raw, _ := json.Marshal(map[string]any{
		"type": "RECEIVER_STATUS",
		"status": map[string]any{
			"applications": []map[string]any{
				{
					"displayName": app,
					"transportId": castTransportID,
				},
			},
		},
	})
	return cast.CastMessage{
		ProtocolVersion: cast.ProtocolVersionCastV2,
		SourceID:        "receiver-0",
		DestinationID:   "sender-human-tracks",
		Namespace:       cast.NamespaceReceiver,
		PayloadType:     cast.PayloadTypeString,
		PayloadUTF8:     string(raw),
	}
}

func buildMediaStatus(req castPlayReq) cast.CastMessage {
	raw, _ := json.Marshal(map[string]any{
		"type": "MEDIA_STATUS",
		"status": []map[string]any{
			{
				"mediaSessionId": req.MediaSessionID,
				"playerState":    "PLAYING",
				"media": map[string]any{
					"metadata": map[string]any{
						"artist":   req.Artist,
						"title":    req.Title,
						"subtitle": req.Subtitle,
					},
				},
			},
		},
	})
	return cast.CastMessage{
		ProtocolVersion: cast.ProtocolVersionCastV2,
		SourceID:        castTransportID,
		DestinationID:   "sender-human-tracks",
		Namespace:       cast.NamespaceMedia,
		PayloadType:     cast.PayloadTypeString,
		PayloadUTF8:     string(raw),
	}
}

func main() {
	httpAddr := flag.String("http-addr", ":8081", "HTTP mock upstream and control API listen address")
	castAddr := flag.String("cast-addr", ":8009", "TLS CastV2 mock speaker listen address")
	haAddr := flag.String("ha-addr", ":8123", "Home Assistant mock WebSocket listen address")
	haToken := flag.String("ha-token", "mock-ha-session", "Expected Home Assistant access token")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	st := newMockState(*haToken)

	cert, err := generateSelfSignedCert()
	if err != nil {
		logger.Error("failed to generate Cast TLS cert", "err", err)
		os.Exit(1)
	}
	castLn, err := tls.Listen("tcp", *castAddr, &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})
	if err != nil {
		logger.Error("failed to listen on Cast address", "addr", *castAddr, "err", err)
		os.Exit(1)
	}
	defer castLn.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go serveCast(ctx, castLn, st, logger)

	httpSrv := &http.Server{
		Addr:              *httpAddr,
		Handler:           newHTTPHandler(st),
		ReadHeaderTimeout: 10 * time.Second,
	}
	haSrv := &http.Server{
		Addr:              *haAddr,
		Handler:           newHAHandler(st, logger),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		logger.Info("mock-ecosystem HTTP listening", "addr", *httpAddr)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("HTTP server failed", "err", err)
			stop()
		}
	}()
	go func() {
		logger.Info("mock-ecosystem Home Assistant WS listening", "addr", *haAddr)
		if err := haSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("HA WS server failed", "err", err)
			stop()
		}
	}()

	<-ctx.Done()
	_ = castLn.Close()
	shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shCtx)
	_ = haSrv.Shutdown(shCtx)
	logger.Info("mock-ecosystem stopped")
}

func serveCast(ctx context.Context, ln net.Listener, st *mockState, logger *slog.Logger) {
	logger.Info("mock-ecosystem CastV2 TLS listening", "addr", ln.Addr().String())
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		go handleCastClient(conn, st)
	}
}

func handleCastClient(conn net.Conn, st *mockState) {
	cc := &castConn{conn: conn}
	st.mu.Lock()
	st.castClients[cc] = struct{}{}
	st.mu.Unlock()
	defer func() {
		st.mu.Lock()
		delete(st.castClients, cc)
		st.mu.Unlock()
		_ = conn.Close()
	}()

	for {
		msg, err := cast.ReadFrame(conn)
		if err != nil {
			return
		}
		var payload map[string]any
		_ = json.Unmarshal([]byte(msg.PayloadUTF8), &payload)
		msgType, _ := payload["type"].(string)

		switch msg.Namespace {
		case cast.NamespaceHeartbeat:
			if msgType == "PING" {
				_ = cc.send(cast.CastMessage{
					ProtocolVersion: cast.ProtocolVersionCastV2,
					SourceID:        "receiver-0",
					DestinationID:   msg.SourceID,
					Namespace:       cast.NamespaceHeartbeat,
					PayloadType:     cast.PayloadTypeString,
					PayloadUTF8:     `{"type":"PONG"}`,
				})
			}
		case cast.NamespaceReceiver:
			if msgType == "GET_STATUS" {
				st.mu.Lock()
				cur := st.castCurrent
				st.mu.Unlock()
				if cur != nil {
					_ = cc.send(buildReceiverStatus(cur.App))
				}
			}
		case cast.NamespaceMedia:
			switch msgType {
			case "GET_STATUS":
				st.mu.Lock()
				cur := st.castCurrent
				st.mu.Unlock()
				if cur != nil {
					_ = cc.send(buildMediaStatus(*cur))
				}
			case "QUEUE_UPDATE":
				jump, _ := payload["jump"].(float64)
				sid, _ := payload["mediaSessionId"].(float64)
				st.mu.Lock()
				st.castSkips = append(st.castSkips, castSkipEvent{
					Timestamp:      time.Now().UTC(),
					MediaSessionID: int64(sid),
					Jump:           int(jump),
					Raw:            payload,
				})
				st.mu.Unlock()
			}
		}
	}
}

func newHAHandler(st *mockState, logger *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("/api/websocket", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			logger.Warn("HA websocket accept failed", "err", err)
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "closed")
		hc := &haConn{conn: conn}
		ctx := r.Context()

		if err := hc.sendJSON(ctx, map[string]any{"type": "auth_required"}); err != nil {
			return
		}
		_, authData, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var auth struct {
			AccessToken string `json:"access_token"`
		}
		_ = json.Unmarshal(authData, &auth)
		if auth.AccessToken != st.haToken {
			_ = hc.sendJSON(ctx, map[string]any{"type": "auth_invalid"})
			return
		}
		if err := hc.sendJSON(ctx, map[string]any{"type": "auth_ok"}); err != nil {
			return
		}

		st.mu.Lock()
		st.haClients[hc] = struct{}{}
		st.mu.Unlock()
		defer func() {
			st.mu.Lock()
			delete(st.haClients, hc)
			st.mu.Unlock()
		}()

		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var cmd map[string]any
			if json.Unmarshal(data, &cmd) != nil {
				continue
			}
			switch cmd["type"] {
			case "subscribe_events":
				_ = hc.sendJSON(ctx, map[string]any{"id": cmd["id"], "type": "result", "success": true})
			case "get_states":
				_ = hc.sendJSON(ctx, map[string]any{"id": cmd["id"], "type": "result", "success": true, "result": []any{}})
			case "call_service":
				if cmd["domain"] == "media_player" && cmd["service"] == "media_next_track" {
					tgt, _ := cmd["target"].(map[string]any)
					eid, _ := tgt["entity_id"].(string)
					st.mu.Lock()
					st.haSkips = append(st.haSkips, eid)
					st.mu.Unlock()
				}
				_ = hc.sendJSON(ctx, map[string]any{"id": cmd["id"], "type": "result", "success": true})
			}
		}
	})
	return mux
}

func newHTTPHandler(st *mockState) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, st.status())
	})

	// Mock community AI blocklist feeds.
	mux.HandleFunc("GET /feeds/mankidev.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"version": 1,
			"artists": [
				{"name": "Glass Harbor", "channelId": "UCAI000000000000000001", "score": 9, "signals": ["name_collision"]},
				{"name": "Slop Machine", "channelId": "UCAI000000000000000002", "score": 10, "signals": ["fast_output"]},
				{"name": "Low Score Borderline", "channelId": "UCAI000000000000000004", "score": 3, "signals": ["all_recent"]}
			]
		}`))
	})
	mux.HandleFunc("GET /feeds/soul-over-ai.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"id": "synthetic-choir", "name": "Synthetic Choir", "removed": false, "youtube": "UCAI000000000000000003"},
			{"id": "cleared-human", "name": "Cleared Human Band", "removed": true, "youtube": "UCAI000000000000000005"},
			{"id": "the-velvet-sundown", "name": "The Velvet Sundown", "removed": false, "youtube": "UCAI000000000000000010"},
			{"id": "breaking-rust", "name": "Breaking Rust", "removed": false, "youtube": "UCAI000000000000000011"}
		]`))
	})
	mux.HandleFunc("GET /feeds/aislist.txt", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("! Mock AiSList blocklist\n@VerifiedSlopChannel\nUCAI000000000000000099\n"))
	})

	// Mock MusicBrainz v2 API.
	mux.HandleFunc("GET /ws/2/artist/", func(w http.ResponseWriter, r *http.Request) {
		q := strings.ToLower(r.URL.Query().Get("query"))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(q, "glass harbor"):
			_, _ = w.Write([]byte(`{"artists":[{"id":"mbid-glass-harbor","name":"Glass Harbor","score":100,"life-span":{"begin":"2015-01-01"}}]}`))
		case strings.Contains(q, "established quartet"):
			_, _ = w.Write([]byte(`{"artists":[{"id":"mbid-quartet","name":"Established Quartet","score":100,"life-span":{"begin":"2008-04-01"}}]}`))
		case strings.Contains(q, "portishead"):
			_, _ = w.Write([]byte(`{"artists":[{"id":"mbid-portishead","name":"Portishead","type":"Group","score":100,"life-span":{"begin":"1991"}}]}`))
		case strings.Contains(q, "katseye"):
			_, _ = w.Write([]byte(`{"artists":[{"id":"mbid-katseye","name":"KATSEYE","type":"Group","score":100,"life-span":{"begin":"2023-11-18"}}]}`))
		case strings.Contains(q, "the velvet sundown"):
			_, _ = w.Write([]byte(`{"artists":[{"id":"mbid-velvet-sundown","name":"The Velvet Sundown","type":"Other","score":100,"tags":[{"count":7,"name":"ai"},{"count":5,"name":"ai generated"}]}]}`))
		default:
			_, _ = w.Write([]byte(`{"artists":[]}`))
		}
	})
	mux.HandleFunc("GET /ws/2/artist/{mbid}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.PathValue("mbid") {
		case "mbid-glass-harbor":
			_, _ = w.Write([]byte(`{"relations":[{"url":{"resource":"https://glassharbor.bandcamp.com"}}]}`))
		case "mbid-portishead":
			_, _ = w.Write([]byte(`{"tags":[{"count":17,"name":"trip hop"}],"relations":[{"url":{"resource":"https://www.discogs.com/artist/2774"}}]}`))
		case "mbid-katseye":
			_, _ = w.Write([]byte(`{"tags":[{"count":5,"name":"pop"}],"relations":[{"url":{"resource":"https://www.discogs.com/artist/14911211"}},{"url":{"resource":"https://www.setlist.fm/setlists/katseye-2be62482.html"}}]}`))
		case "mbid-velvet-sundown":
			_, _ = w.Write([]byte(`{"tags":[{"count":7,"name":"ai"},{"count":5,"name":"ai generated"}],"relations":[{"url":{"resource":"https://www.wikidata.org/wiki/Q135207113"}}]}`))
		default:
			_, _ = w.Write([]byte(`{"relations":[]}`))
		}
	})
	mux.HandleFunc("GET /ws/2/release-group", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"release-groups":[]}`))
	})

	// Mock YouTube Music WEB_REMIX endpoints.
	mux.HandleFunc("POST /youtubei/v1/search", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		q := strings.ToLower(body.Query)
		switch {
		case strings.Contains(q, "velocity prompt bot"):
			writeJSON(w, http.StatusOK, map[string]any{
				"contents": map[string]any{
					"items": []any{
						map[string]any{
							"title":              map[string]any{"runs": []any{map[string]any{"text": "Velocity Prompt Bot"}}},
							"navigationEndpoint": map[string]any{"browseEndpoint": map[string]any{"browseId": "UCVEL00000000000000001"}},
						},
					},
				},
			})
		case strings.Contains(q, "disclosed synth"):
			writeJSON(w, http.StatusOK, map[string]any{
				"contents": map[string]any{
					"items": []any{
						map[string]any{
							"title":              map[string]any{"runs": []any{map[string]any{"text": "Disclosed Synth"}}},
							"navigationEndpoint": map[string]any{"browseEndpoint": map[string]any{"browseId": "UCDISC0000000000000001"}},
						},
					},
				},
			})
		default:
			writeJSON(w, http.StatusOK, map[string]any{"contents": map[string]any{}})
		}
	})
	mux.HandleFunc("POST /youtubei/v1/browse", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			BrowseID string `json:"browseId"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch body.BrowseID {
		case "UCVEL00000000000000001":
			items := make([]any, 0, 24)
			for i := 0; i < 24; i++ {
				items = append(items, map[string]any{
					"musicTwoRowItemRenderer": map[string]any{
						"subtitle": map[string]any{"runs": []any{map[string]any{"text": "Single • 2025"}}},
					},
				})
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"sections": []any{map[string]any{"musicCarouselShelfRenderer": map[string]any{"contents": items}}},
			})
		case "UCDISC0000000000000001":
			writeJSON(w, http.StatusOK, map[string]any{
				"header": map[string]any{
					"musicImmersiveHeaderRenderer": map[string]any{
						"description": map[string]any{"runs": []any{map[string]any{"text": "All tracks made with Suno AI"}}},
					},
				},
			})
		default:
			writeJSON(w, http.StatusOK, map[string]any{})
		}
	})

	// Mock external verdict webhook.
	mux.HandleFunc("POST /webhook/verdict", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Artist string `json:"artist"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if strings.EqualFold(strings.TrimSpace(req.Artist), "Webhook Bot") {
			writeJSON(w, http.StatusOK, map[string]string{"verdict": "skip", "reason": "mock webhook classifier"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"verdict": "unknown"})
	})

	// Control API for integration tests & interactive DevContainer exploration.
	mux.HandleFunc("POST /mock/reset", func(w http.ResponseWriter, _ *http.Request) {
		st.reset()
		writeJSON(w, http.StatusOK, st.status())
	})
	mux.HandleFunc("POST /mock/cast/play", func(w http.ResponseWriter, r *http.Request) {
		var req castPlayReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		st.broadcastCast(req)
		writeJSON(w, http.StatusOK, map[string]string{"status": "broadcasted"})
	})
	mux.HandleFunc("GET /mock/cast/skips", func(w http.ResponseWriter, _ *http.Request) {
		st.mu.Lock()
		events := append([]castSkipEvent(nil), st.castSkips...)
		st.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"count": len(events), "events": events})
	})
	mux.HandleFunc("POST /mock/ha/play", func(w http.ResponseWriter, r *http.Request) {
		var req haPlayReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
			return
		}
		wsCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		st.broadcastHA(wsCtx, req)
		writeJSON(w, http.StatusOK, map[string]string{"status": "broadcasted"})
	})
	mux.HandleFunc("GET /mock/ha/skips", func(w http.ResponseWriter, _ *http.Request) {
		st.mu.Lock()
		entities := append([]string(nil), st.haSkips...)
		st.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"count": len(entities), "entities": entities})
	})

	return mux
}

func generateSelfSignedCert() (tls.Certificate, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "mock-cast.example.local"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost", "mock-ecosystem"},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}, nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
