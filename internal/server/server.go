package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/scubadam/human-tracks/internal/cast"
	"github.com/scubadam/human-tracks/internal/config"
	"github.com/scubadam/human-tracks/internal/engine"
	"github.com/scubadam/human-tracks/internal/feeds"
	"github.com/scubadam/human-tracks/internal/homeassistant"
	"github.com/scubadam/human-tracks/internal/store"
)

type Server struct {
	apiToken string
	store    *store.Store
	feeds    *feeds.Index
	engine   *engine.Engine
	cast     *cast.Watcher
	ha       *homeassistant.Watcher
	staticFS fs.FS
}

func New(apiToken string, st *store.Store, idx *feeds.Index, eng *engine.Engine, cw *cast.Watcher, hw *homeassistant.Watcher, staticFS fs.FS) *Server {
	return &Server{
		apiToken: strings.TrimSpace(apiToken),
		store:    st,
		feeds:    idx,
		engine:   eng,
		cast:     cw,
		ha:       hw,
		staticFS: staticFS,
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)

	api := http.NewServeMux()
	api.HandleFunc("POST /api/v1/check", s.handleCheck)
	api.HandleFunc("GET /api/v1/status", s.handleStatus)
	api.HandleFunc("GET /api/v1/policy", s.handleGetPolicy)
	api.HandleFunc("PUT /api/v1/policy", s.handlePutPolicy)
	api.HandleFunc("GET /api/v1/lists", s.handleGetLists)
	api.HandleFunc("POST /api/v1/lists/allow", s.makeListHandler("allow", true))
	api.HandleFunc("DELETE /api/v1/lists/allow", s.makeListHandler("allow", false))
	api.HandleFunc("POST /api/v1/lists/block", s.makeListHandler("block", true))
	api.HandleFunc("DELETE /api/v1/lists/block", s.makeListHandler("block", false))
	api.HandleFunc("POST /api/v1/feeds/sync", s.handleFeedSync)
	api.HandleFunc("GET /api/v1/history", s.handleGetHistory)
	api.HandleFunc("DELETE /api/v1/history", s.handleDeleteHistory)

	cop := http.NewCrossOriginProtection()
	mux.Handle("/api/", cop.Handler(s.authMiddleware(api)))
	if s.staticFS != nil {
		mux.Handle("/", http.FileServer(http.FS(s.staticFS)))
	}
	return s.securityHeaders(mux)
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'")
		next.ServeHTTP(w, r)
	})
}

func requireJSONContentType(w http.ResponseWriter, r *http.Request) bool {
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Content-Type must be application/json"})
		return false
	}
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil || mt != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Content-Type must be application/json"})
		return false
	}
	return true
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	if s.apiToken == "" {
		return next
	}
	expected := "Bearer " + s.apiToken
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("Authorization")
		if len(got) != len(expected) || subtle.ConstantTimeCompare([]byte(got), []byte(expected)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleCheck(w http.ResponseWriter, r *http.Request) {
	if !requireJSONContentType(w, r) {
		return
	}
	var in engine.TrackInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if strings.TrimSpace(in.Source) == "" {
		in.Source = "api"
	}
	res := s.engine.Check(r.Context(), in)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	var artists, channels int
	feedStatuses := []feeds.FeedStatus{}
	if s.feeds != nil {
		artists, channels = s.feeds.Totals()
		feedStatuses = s.feeds.Statuses()
	}
	var castDevices []cast.DeviceStatus
	if s.cast != nil {
		castDevices = s.cast.Devices()
	} else {
		castDevices = []cast.DeviceStatus{}
	}
	var haStatus homeassistant.Status
	if s.ha != nil {
		haStatus = s.ha.Status()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"policy":          s.store.Policy(),
		"cache_size":      s.store.CacheSize(),
		"feed_artists":    artists,
		"feed_channels":   channels,
		"feeds":           feedStatuses,
		"cast_devices":    castDevices,
		"home_assistant":  haStatus,
		"auth_configured": s.apiToken != "",
	})
}

func (s *Server) handleGetPolicy(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.store.Policy())
}

func (s *Server) handlePutPolicy(w http.ResponseWriter, r *http.Request) {
	if !requireJSONContentType(w, r) {
		return
	}
	var pol config.PolicyConfig
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&pol); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if err := s.store.SetPolicy(pol); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, s.store.Policy())
}

func (s *Server) handleGetLists(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.store.Lists())
}

type listMutation struct {
	Kind  string `json:"kind"`  // artist | channel_id | pattern
	Value string `json:"value"` // e.g., "Some Band"
}

func (s *Server) makeListHandler(target string, add bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requireJSONContentType(w, r) {
			return
		}
		var m listMutation
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&m); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
			return
		}
		if strings.TrimSpace(m.Kind) == "" {
			m.Kind = "artist"
		}
		if err := s.store.ModifyList(target, add, m.Kind, m.Value); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, s.store.Lists())
	}
}

func (s *Server) handleFeedSync(w http.ResponseWriter, r *http.Request) {
	if s.feeds == nil {
		writeJSON(w, http.StatusOK, map[string]any{"feeds": []feeds.FeedStatus{}})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	syncErr := s.feeds.SyncAll(ctx)
	if err := s.store.SaveFeedSnapshot(s.feeds.ExportSnapshot()); err != nil {
		slog.Warn("failed to save feed snapshot", "err", err)
	}
	artists, channels := s.feeds.Totals()
	resp := map[string]any{
		"feed_artists":  artists,
		"feed_channels": channels,
		"feeds":         s.feeds.Statuses(),
	}
	if syncErr != nil {
		resp["warning"] = syncErr.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGetHistory(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 1000 {
			limit = n
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": s.store.History(limit)})
}

func (s *Server) handleDeleteHistory(w http.ResponseWriter, _ *http.Request) {
	if err := s.store.ClearHistory(); err != nil {
		slog.Error("failed to clear history", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to clear history"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "cleared"})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
