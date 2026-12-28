package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/scubadam/human-tracks/internal/auth"
	"github.com/scubadam/human-tracks/internal/cast"
	"github.com/scubadam/human-tracks/internal/config"
	"github.com/scubadam/human-tracks/internal/engine"
	"github.com/scubadam/human-tracks/internal/feeds"
	"github.com/scubadam/human-tracks/internal/homeassistant"
	"github.com/scubadam/human-tracks/internal/store"
)

type ctxKey string

const actorCtxKey ctxKey = "auth_actor"

type Server struct {
	apiToken string
	store    *store.Store
	feeds    *feeds.Index
	engine   *engine.Engine
	cast     *cast.Watcher
	ha       *homeassistant.Watcher
	oidc     *auth.OIDCManager
	staticFS fs.FS
}

func (s *Server) SetOIDC(mgr *auth.OIDCManager) {
	s.oidc = mgr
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

	cop := http.NewCrossOriginProtection()
	mux.HandleFunc("GET /auth/info", s.handleAuthInfo)
	mux.HandleFunc("GET /auth/oidc/login", s.handleOIDCLogin)
	mux.HandleFunc("GET /auth/oidc/callback", s.handleOIDCCallback)
	mux.Handle("POST /auth/logout", cop.Handler(http.HandlerFunc(s.handleLogout)))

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
	api.HandleFunc("GET /api/v1/keys", s.handleListKeys)
	api.HandleFunc("POST /api/v1/keys", s.handleCreateKey)
	api.HandleFunc("DELETE /api/v1/keys/{id}", s.handleDeleteKey)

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

func (s *Server) oidcEnabled() bool {
	return s.oidc != nil && s.oidc.Enabled()
}

func (s *Server) authRequired() bool {
	return s.apiToken != "" || s.oidcEnabled() || s.store.HasAPIKeys()
}

func (s *Server) authenticateRequest(r *http.Request) (ok bool, method string, actor string, sess *store.Session) {
	if authHdr := r.Header.Get("Authorization"); strings.HasPrefix(authHdr, "Bearer ") {
		raw := strings.TrimPrefix(authHdr, "Bearer ")
		if s.apiToken != "" {
			expected := s.apiToken
			if len(raw) == len(expected) && subtle.ConstantTimeCompare([]byte(raw), []byte(expected)) == 1 {
				return true, "api_token", "static-token", nil
			}
		}
		if key, valid := s.store.ValidateAPIKey(raw); valid {
			return true, "api_key", key.Name, nil
		}
	}
	if s.oidc != nil {
		if sv, valid := s.oidc.SessionFromRequest(r); valid {
			return true, "oidc", sv.Username, &sv
		}
	}
	return false, "none", "", nil
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.authRequired() {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), actorCtxKey, "local")))
			return
		}
		ok, _, actor, _ := s.authenticateRequest(r)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), actorCtxKey, actor)))
	})
}

func (s *Server) handleAuthInfo(w http.ResponseWriter, r *http.Request) {
	authReq := s.authRequired()
	ok, method, _, sess := s.authenticateRequest(r)
	if !authReq && !ok {
		ok = true
		method = "none"
	}
	providerName := "SSO"
	if s.oidc != nil {
		providerName = s.oidc.ProviderName()
	}
	var userPayload any
	if sess != nil {
		userPayload = map[string]string{
			"subject":  sess.Subject,
			"username": sess.Username,
			"email":    sess.Email,
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"auth_required":      authReq,
		"authenticated":      ok,
		"auth_method":        method,
		"oidc_enabled":       s.oidcEnabled(),
		"oidc_provider_name": providerName,
		"token_auth_enabled": s.apiToken != "" || s.store.HasAPIKeys(),
		"user":               userPayload,
	})
}

func (s *Server) handleOIDCLogin(w http.ResponseWriter, r *http.Request) {
	if !s.oidcEnabled() {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "OIDC is not enabled"})
		return
	}
	s.oidc.HandleLogin(w, r)
}

func (s *Server) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	if !s.oidcEnabled() {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "OIDC is not enabled"})
		return
	}
	s.oidc.HandleCallback(w, r)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if s.oidc != nil {
		s.oidc.HandleLogout(w, r)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "logged_out"})
}

func (s *Server) handleListKeys(w http.ResponseWriter, _ *http.Request) {
	keys, err := s.store.ListAPIKeys()
	if err != nil {
		slog.Error("failed to list API keys", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list API keys"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

func (s *Server) handleCreateKey(w http.ResponseWriter, r *http.Request) {
	if !requireJSONContentType(w, r) {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	actor, _ := r.Context().Value(actorCtxKey).(string)
	meta, rawKey, err := s.store.CreateAPIKey(req.Name, actor)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"key":   meta,
		"token": rawKey,
	})
}

func (s *Server) handleDeleteKey(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.RevokeAPIKey(id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "API key not found"})
			return
		}
		slog.Error("failed to revoke API key", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to revoke API key"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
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
		"auth_configured": s.authRequired(),
		"oidc_enabled":    s.oidcEnabled(),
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
