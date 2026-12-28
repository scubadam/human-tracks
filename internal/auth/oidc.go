package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/scubadam/human-tracks/internal/config"
	"github.com/scubadam/human-tracks/internal/store"
)

const (
	SessionCookieName = "human_tracks_session"
	StateCookieName   = "human_tracks_oidc_state"

	maxPendingStates = 256
	pendingStateTTL  = 10 * time.Minute
)

type pendingLogin struct {
	nonce     string
	verifier  string
	expiresAt time.Time
}

// OIDCManager handles Authorization Code + PKCE S256 login against any OIDC provider.
type OIDCManager struct {
	cfg        config.OIDCConfig
	store      *store.Store
	logger     *slog.Logger
	httpClient *http.Client

	mu       sync.Mutex
	provider *oidc.Provider
	pending  map[string]pendingLogin
}

func NewOIDCManager(cfg config.OIDCConfig, st *store.Store, logger *slog.Logger) *OIDCManager {
	if logger == nil {
		logger = slog.Default()
	}
	return &OIDCManager{
		cfg:        cfg,
		store:      st,
		logger:     logger,
		httpClient: &http.Client{Timeout: 10 * time.Second},
		pending:    make(map[string]pendingLogin),
	}
}

// SetHTTPClient overrides the HTTP client used for OIDC discovery, JWKS, and token exchange.
func (m *OIDCManager) SetHTTPClient(client *http.Client) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if client != nil {
		m.httpClient = client
	}
}

func (m *OIDCManager) Enabled() bool {
	return m != nil && m.cfg.Enabled
}

func (m *OIDCManager) ProviderName() string {
	if m == nil || strings.TrimSpace(m.cfg.ProviderName) == "" {
		return "SSO"
	}
	return m.cfg.ProviderName
}

func (m *OIDCManager) ensureProvider(ctx context.Context) (*oidc.Provider, oauth2.Config, error) {
	m.mu.Lock()
	cached := m.provider
	client := m.httpClient
	m.mu.Unlock()

	if cached == nil {
		dctx := oidc.ClientContext(ctx, client)
		p, err := oidc.NewProvider(dctx, strings.TrimSpace(m.cfg.IssuerURL))
		if err != nil {
			return nil, oauth2.Config{}, err
		}
		m.mu.Lock()
		if m.provider == nil {
			m.provider = p
		}
		cached = m.provider
		m.mu.Unlock()
	}

	scopes := m.cfg.Scopes
	if len(scopes) == 0 {
		scopes = []string{oidc.ScopeOpenID, "profile", "email"}
	}
	oauthCfg := oauth2.Config{
		ClientID:     m.cfg.ClientID,
		ClientSecret: m.cfg.ClientSecret,
		Endpoint:     cached.Endpoint(),
		RedirectURL:  m.cfg.RedirectURL,
		Scopes:       scopes,
	}
	return cached, oauthCfg, nil
}

func (m *OIDCManager) isSecureRequest(r *http.Request) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(m.cfg.RedirectURL)), "https://") ||
		r.TLS != nil ||
		strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (m *OIDCManager) HandleLogin(w http.ResponseWriter, r *http.Request) {
	if !m.Enabled() {
		http.Error(w, "OIDC is not enabled", http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	_, oauthCfg, err := m.ensureProvider(ctx)
	if err != nil {
		m.logger.Warn("OIDC discovery failed", "issuer", m.cfg.IssuerURL, "err", err)
		writeAuthJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "OIDC identity provider is temporarily unavailable"})
		return
	}

	state, err := randomURLToken(32)
	if err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to initialize login state"})
		return
	}
	nonce, err := randomURLToken(32)
	if err != nil {
		writeAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to initialize login nonce"})
		return
	}
	verifier := oauth2.GenerateVerifier()

	if !m.savePending(state, pendingLogin{
		nonce:     nonce,
		verifier:  verifier,
		expiresAt: time.Now().UTC().Add(pendingStateTTL),
	}) {
		writeAuthJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many pending sign-in requests"})
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     StateCookieName,
		Value:    state,
		Path:     "/auth/oidc/callback",
		MaxAge:   int(pendingStateTTL.Seconds()),
		HttpOnly: true,
		Secure:   m.isSecureRequest(r),
		SameSite: http.SameSiteLaxMode,
	})

	target := oauthCfg.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier))
	http.Redirect(w, r, target, http.StatusFound)
}

func (m *OIDCManager) HandleCallback(w http.ResponseWriter, r *http.Request) {
	if !m.Enabled() {
		http.Error(w, "OIDC is not enabled", http.StatusNotFound)
		return
	}
	secure := m.isSecureRequest(r)
	clearStateCookie := func() {
		http.SetCookie(w, &http.Cookie{
			Name:     StateCookieName,
			Value:    "",
			Path:     "/auth/oidc/callback",
			MaxAge:   -1,
			HttpOnly: true,
			Secure:   secure,
			SameSite: http.SameSiteLaxMode,
		})
	}
	defer clearStateCookie()

	if errParam := strings.TrimSpace(r.URL.Query().Get("error")); errParam != "" {
		writeAuthJSON(w, http.StatusUnauthorized, map[string]string{"error": "identity provider denied sign-in"})
		return
	}

	state := r.URL.Query().Get("state")
	cookie, err := r.Cookie(StateCookieName)
	if err != nil || state == "" || len(cookie.Value) != len(state) ||
		subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(state)) != 1 {
		writeAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid or missing OIDC state"})
		return
	}

	pending, ok := m.consumePending(state)
	if !ok {
		writeAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "OIDC sign-in session expired or already used"})
		return
	}

	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		writeAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "missing authorization code"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	provider, oauthCfg, err := m.ensureProvider(ctx)
	if err != nil {
		m.logger.Warn("OIDC discovery failed during callback", "err", err)
		writeAuthJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "OIDC identity provider is unavailable"})
		return
	}

	ctx = oidc.ClientContext(ctx, m.httpClient)
	oauthToken, err := oauthCfg.Exchange(ctx, code, oauth2.VerifierOption(pending.verifier))
	if err != nil {
		m.logger.Warn("OIDC token exchange failed", "err", err)
		writeAuthJSON(w, http.StatusUnauthorized, map[string]string{"error": "failed to exchange authorization code"})
		return
	}

	rawIDToken, ok := oauthToken.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		writeAuthJSON(w, http.StatusUnauthorized, map[string]string{"error": "identity provider did not return an ID token"})
		return
	}

	verifier := provider.Verifier(&oidc.Config{ClientID: m.cfg.ClientID})
	idToken, err := verifier.Verify(ctx, rawIDToken)
	if err != nil {
		m.logger.Warn("OIDC ID token verification failed", "err", err)
		writeAuthJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid ID token"})
		return
	}

	if len(idToken.Nonce) != len(pending.nonce) ||
		subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(pending.nonce)) != 1 {
		writeAuthJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid ID token nonce"})
		return
	}

	var claims struct {
		Subject           string   `json:"sub"`
		PreferredUsername string   `json:"preferred_username"`
		Name              string   `json:"name"`
		Email             string   `json:"email"`
		Groups            []string `json:"groups"`
	}
	if err := idToken.Claims(&claims); err != nil {
		writeAuthJSON(w, http.StatusUnauthorized, map[string]string{"error": "failed to parse ID token claims"})
		return
	}
	if claims.Subject == "" {
		claims.Subject = idToken.Subject
	}

	if !m.isAuthorized(claims.Subject, claims.Email, claims.PreferredUsername, claims.Groups) {
		m.logger.Warn("OIDC user rejected by allow policy", "sub", claims.Subject, "username", claims.PreferredUsername)
		writeAuthJSON(w, http.StatusForbidden, map[string]string{"error": "user is not authorized for this instance"})
		return
	}

	displayUser := firstNonEmpty(claims.PreferredUsername, claims.Email, claims.Name, claims.Subject)
	ttl := time.Duration(m.cfg.SessionHours) * time.Hour
	if ttl <= 0 {
		ttl = 168 * time.Hour
	}
	sessionToken, err := m.store.CreateSession(claims.Subject, displayUser, claims.Email, ttl)
	if err != nil {
		m.logger.Error("failed to create session", "err", err)
		writeAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create session"})
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    sessionToken,
		Path:     "/",
		MaxAge:   int(ttl.Seconds()),
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/", http.StatusFound)
}

func (m *OIDCManager) HandleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(SessionCookieName); err == nil && cookie.Value != "" {
		_ = m.store.DeleteSession(cookie.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   m.isSecureRequest(r),
		SameSite: http.SameSiteLaxMode,
	})
	writeAuthJSON(w, http.StatusOK, map[string]string{"status": "logged_out"})
}

func (m *OIDCManager) SessionFromRequest(r *http.Request) (store.Session, bool) {
	if m == nil || m.store == nil {
		return store.Session{}, false
	}
	cookie, err := r.Cookie(SessionCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return store.Session{}, false
	}
	return m.store.GetSession(cookie.Value)
}

func (m *OIDCManager) savePending(state string, entry pendingLogin) bool {
	now := time.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, v := range m.pending {
		if now.After(v.expiresAt) {
			delete(m.pending, k)
		}
	}
	if len(m.pending) >= maxPendingStates {
		return false
	}
	m.pending[state] = entry
	return true
}

func (m *OIDCManager) consumePending(state string) (pendingLogin, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.pending[state]
	if !ok {
		return pendingLogin{}, false
	}
	delete(m.pending, state)
	if time.Now().UTC().After(entry.expiresAt) {
		return pendingLogin{}, false
	}
	return entry, true
}

func (m *OIDCManager) isAuthorized(subject, email, username string, groups []string) bool {
	if len(m.cfg.AllowedUsers) > 0 {
		candidates := []string{subject, email, username}
		matched := false
		for _, allowed := range m.cfg.AllowedUsers {
			a := strings.TrimSpace(allowed)
			if a == "" {
				continue
			}
			for _, c := range candidates {
				if c != "" && strings.EqualFold(a, c) {
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if !matched {
			return false
		}
	}

	if len(m.cfg.AllowedGroups) > 0 {
		matched := false
		for _, allowed := range m.cfg.AllowedGroups {
			a := strings.TrimSpace(allowed)
			if a == "" {
				continue
			}
			for _, g := range groups {
				if strings.EqualFold(a, strings.TrimSpace(g)) {
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func randomURLToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("rand read: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func writeAuthJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
