package homeassistant

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/scubadam/human-tracks/internal/config"
	"github.com/scubadam/human-tracks/internal/engine"
	"github.com/scubadam/human-tracks/internal/normalize"
	"github.com/scubadam/human-tracks/internal/store"
)

type Watcher struct {
	cfg    config.HomeAssistantConfig
	eng    *engine.Engine
	store  *store.Store
	logger *slog.Logger

	msgID atomic.Int64

	mu         sync.Mutex
	connected  bool
	lastError  string
	lastTracks map[string]string
}

type Status struct {
	Enabled   bool   `json:"enabled"`
	Connected bool   `json:"connected"`
	LastError string `json:"last_error,omitempty"`
}

func NewWatcher(cfg config.HomeAssistantConfig, eng *engine.Engine, st *store.Store, logger *slog.Logger) *Watcher {
	if logger == nil {
		logger = slog.Default()
	}
	return &Watcher{
		cfg:        cfg,
		eng:        eng,
		store:      st,
		logger:     logger,
		lastTracks: make(map[string]string),
	}
}

func (w *Watcher) Status() Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	return Status{
		Enabled:   w.cfg.Enabled,
		Connected: w.connected,
		LastError: w.lastError,
	}
}

func (w *Watcher) Start(ctx context.Context) {
	if !w.cfg.Enabled || strings.TrimSpace(w.cfg.URL) == "" || strings.TrimSpace(w.cfg.Token) == "" {
		return
	}
	backoff := 2 * time.Second
	for {
		started := time.Now()
		err := w.runSession(ctx)
		w.setConnected(false, err)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > 60*time.Second {
			backoff = 2 * time.Second
		}
		w.logger.Warn("home assistant websocket disconnected, retrying", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
			if backoff < 30*time.Second {
				backoff *= 2
			}
		}
	}
}

func (w *Watcher) runSession(ctx context.Context) error {
	wsURL, err := toWSURL(w.cfg.URL)
	if err != nil {
		return err
	}
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"User-Agent": {"HumanTracks/0.4.0"}},
	})
	if err != nil {
		return fmt.Errorf("dial HA websocket: %w", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "shutdown")
	conn.SetReadLimit(16 << 20)

	// Expect auth_required and require auth_ok before marking connected.
	var authMsg struct {
		Type string `json:"type"`
	}
	if err := readJSON(ctx, conn, &authMsg); err != nil {
		return err
	}
	if authMsg.Type != "auth_required" {
		return fmt.Errorf("unexpected home assistant handshake message: %q", authMsg.Type)
	}
	if err := writeJSON(ctx, conn, map[string]any{
		"type":         "auth",
		"access_token": w.cfg.Token,
	}); err != nil {
		return err
	}
	if err := readJSON(ctx, conn, &authMsg); err != nil {
		return err
	}
	if authMsg.Type != "auth_ok" {
		return fmt.Errorf("home assistant auth failed: %s", authMsg.Type)
	}

	w.setConnected(true, nil)
	var writeMu sync.Mutex
	var evalWG sync.WaitGroup
	defer evalWG.Wait()
	safeWrite := func(payload any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return writeJSON(ctx, conn, payload)
	}

	// Subscribe to state_changed events and fetch current states.
	subID := w.msgID.Add(1)
	if err := safeWrite(map[string]any{
		"id":         subID,
		"type":       "subscribe_events",
		"event_type": "state_changed",
	}); err != nil {
		return err
	}
	statesID := w.msgID.Add(1)
	if err := safeWrite(map[string]any{
		"id":   statesID,
		"type": "get_states",
	}); err != nil {
		return err
	}

	for {
		var env struct {
			ID      int64           `json:"id"`
			Type    string          `json:"type"`
			Success bool            `json:"success"`
			Result  json.RawMessage `json:"result"`
			Event   struct {
				Data struct {
					EntityID string      `json:"entity_id"`
					NewState entityState `json:"new_state"`
				} `json:"data"`
			} `json:"event"`
		}
		if err := readJSON(ctx, conn, &env); err != nil {
			return err
		}
		switch env.Type {
		case "result":
			if env.ID == statesID && env.Success {
				var states []entityState
				if json.Unmarshal(env.Result, &states) == nil {
					for _, st := range states {
						w.evaluateState(ctx, &evalWG, safeWrite, st)
					}
				}
			}
		case "event":
			w.evaluateState(ctx, &evalWG, safeWrite, env.Event.Data.NewState)
		}
	}
}

type entityState struct {
	EntityID   string `json:"entity_id"`
	State      string `json:"state"`
	Attributes struct {
		FriendlyName string `json:"friendly_name"`
		AppName      string `json:"app_name"`
		MediaArtist  string `json:"media_artist"`
		MediaTitle   string `json:"media_title"`
		MediaAlbum   string `json:"media_album_name"`
	} `json:"attributes"`
}

func (w *Watcher) evaluateState(ctx context.Context, evalWG *sync.WaitGroup, safeWrite func(any) error, st entityState) {
	if st.EntityID == "" || !w.matchesEntity(st.EntityID) {
		return
	}
	if !strings.EqualFold(st.State, "playing") {
		w.mu.Lock()
		delete(w.lastTracks, st.EntityID)
		w.mu.Unlock()
		return
	}
	if !appAllowed(st.Attributes.AppName, w.cfg.OnlyApps) {
		return
	}

	primary, _, inferredTitle := normalize.SplitArtists(st.Attributes.MediaArtist, st.Attributes.MediaTitle, "")
	if primary == "" && inferredTitle == "" {
		return
	}
	trackKey := normalize.ArtistKey(primary) + "::" + strings.ToLower(strings.TrimSpace(inferredTitle))

	w.mu.Lock()
	if w.lastTracks[st.EntityID] == trackKey {
		w.mu.Unlock()
		return
	}
	w.lastTracks[st.EntityID] = trackKey
	w.mu.Unlock()

	deviceName := st.Attributes.FriendlyName
	if deviceName == "" {
		deviceName = st.EntityID
	}
	tr := engine.TrackInput{
		Artist:     st.Attributes.MediaArtist,
		Title:      st.Attributes.MediaTitle,
		Album:      st.Attributes.MediaAlbum,
		Source:     "home_assistant",
		DeviceName: deviceName,
	}

	// Offload evaluation so slow external lookups never stall the WebSocket reader loop.
	evalWG.Add(1)
	go func() {
		defer evalWG.Done()
		res := w.eng.Check(ctx, tr)
		if res.Verdict != engine.VerdictSkip {
			return
		}
		w.mu.Lock()
		stillPlaying := w.lastTracks[st.EntityID] == trackKey
		w.mu.Unlock()
		if !stillPlaying || ctx.Err() != nil {
			return
		}

		pol := w.store.Policy()
		if ok, reason := w.eng.Guard().AllowSkip("ha:"+st.EntityID, trackKey, pol.SkipDedupSeconds, pol.MaxConsecutiveSkips, pol.CooldownSeconds); !ok {
			w.logger.Info("HA skip suppressed by guard", "entity", st.EntityID, "artist", res.Artist, "reason", reason)
			return
		}

		err := safeWrite(map[string]any{
			"id":      w.msgID.Add(1),
			"type":    "call_service",
			"domain":  "media_player",
			"service": "media_next_track",
			"target":  map[string]any{"entity_id": st.EntityID},
		})
		if err != nil {
			w.logger.Warn("HA media_next_track call failed", "entity", st.EntityID, "err", err)
			return
		}
		w.eng.RecordSkipExecuted(tr, res)
		w.logger.Info("skipping AI track via Home Assistant", "entity", st.EntityID, "artist", res.Artist, "rule", res.MatchedRule)
	}()
}

func (w *Watcher) matchesEntity(entityID string) bool {
	if len(w.cfg.EntityGlobs) == 0 {
		return strings.HasPrefix(entityID, "media_player.")
	}
	for _, g := range w.cfg.EntityGlobs {
		if ok, _ := path.Match(g, entityID); ok {
			return true
		}
	}
	return false
}

func (w *Watcher) setConnected(c bool, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.connected = c
	if err != nil {
		w.lastError = err.Error()
	} else {
		w.lastError = ""
	}
}

func appAllowed(appName string, allowList []string) bool {
	if len(allowList) == 0 {
		return true
	}
	target := strings.ToLower(strings.TrimSpace(appName))
	for _, a := range allowList {
		if strings.ToLower(strings.TrimSpace(a)) == target {
			return true
		}
	}
	return false
}

func toWSURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("unsupported Home Assistant URL scheme %q", u.Scheme)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/websocket"
	return u.String(), nil
}

func readJSON(ctx context.Context, conn *websocket.Conn, out any) error {
	_, data, err := conn.Read(ctx)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func writeJSON(ctx context.Context, conn *websocket.Conn, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return conn.Write(ctx, websocket.MessageText, raw)
}
