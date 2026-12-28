package auth

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/scubadam/human-tracks/internal/config"
	"github.com/scubadam/human-tracks/internal/store"
)

type mockOIDCIdP struct {
	server *httptest.Server
	key    *rsa.PrivateKey
	kid    string

	mu            sync.Mutex
	failDiscovery bool
	lastVerifier  string
	nextNonce     string
	nextClaims    map[string]any
	lastChallenge string
}

func newMockOIDCIdP(t *testing.T) *mockOIDCIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	idp := &mockOIDCIdP{
		key: key,
		kid: "test-key-1",
		nextClaims: map[string]any{
			"sub":                "user-1",
			"preferred_username": "listener",
			"email":              "listener@example.test",
			"groups":             []string{"members"},
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		idp.mu.Lock()
		fail := idp.failDiscovery
		idp.mu.Unlock()
		if fail {
			http.Error(w, "booting", http.StatusServiceUnavailable)
			return
		}
		issuer := idp.server.URL
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 issuer,
			"authorization_endpoint": issuer + "/authorize",
			"token_endpoint":         issuer + "/token",
			"jwks_uri":               issuer + "/jwks",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		n := base64.RawURLEncoding.EncodeToString(idp.key.N.Bytes())
		e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(idp.key.E)).Bytes())
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{
				{"kty": "RSA", "use": "sig", "alg": "RS256", "kid": idp.kid, "n": n, "e": e},
			},
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		verifier := r.FormValue("code_verifier")
		idp.mu.Lock()
		idp.lastVerifier = verifier
		challenge := idp.lastChallenge
		nonce := idp.nextNonce
		claims := make(map[string]any, len(idp.nextClaims)+5)
		for k, v := range idp.nextClaims {
			claims[k] = v
		}
		idp.mu.Unlock()

		sum := sha256.Sum256([]byte(verifier))
		gotChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
		if challenge == "" || gotChallenge != challenge {
			http.Error(w, "invalid pkce verifier", http.StatusBadRequest)
			return
		}

		now := time.Now().UTC()
		claims["iss"] = idp.server.URL
		claims["aud"] = "ht-client"
		claims["iat"] = now.Unix()
		claims["exp"] = now.Add(5 * time.Minute).Unix()
		claims["nonce"] = nonce

		idToken := signRS256JWT(t, idp.key, idp.kid, claims)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "mock-access",
			"token_type":   "Bearer",
			"id_token":     idToken,
		})
	})

	idp.server = httptest.NewServer(mux)
	t.Cleanup(idp.server.Close)
	return idp
}

func signRS256JWT(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	hdrJSON, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": kid})
	payJSON, _ := json.Marshal(claims)
	signingInput := base64.RawURLEncoding.EncodeToString(hdrJSON) + "." + base64.RawURLEncoding.EncodeToString(payJSON)
	h := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, h[:])
	if err != nil {
		t.Fatal(err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestOIDCLoginCallbackPoliciesAndLazyRecovery(t *testing.T) {
	idp := newMockOIDCIdP(t)
	idp.failDiscovery = true

	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	cfg.OIDC = config.OIDCConfig{
		Enabled:       true,
		IssuerURL:     idp.server.URL,
		ClientID:      "ht-client",
		RedirectURL:   "http://app.example.test/auth/oidc/callback",
		Scopes:        []string{"openid", "profile", "email"},
		AllowedUsers:  []string{"listener@example.test"},
		AllowedGroups: []string{"members"},
		ProviderName:  "MockID",
		SessionHours:  24,
	}

	st, err := store.Open(cfg.DataDir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	mgr := NewOIDCManager(cfg.OIDC, st, nil)
	mgr.SetHTTPClient(idp.server.Client())

	startLogin := func() (state string, stateCookie *http.Cookie) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/auth/oidc/login", nil)
		rec := httptest.NewRecorder()
		mgr.HandleLogin(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("expected 302 from login, got %d (%s)", rec.Code, rec.Body.String())
		}
		loc, err := url.Parse(rec.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		q := loc.Query()
		idp.mu.Lock()
		idp.lastChallenge = q.Get("code_challenge")
		idp.nextNonce = q.Get("nonce")
		idp.mu.Unlock()
		if q.Get("code_challenge_method") != "S256" {
			t.Fatalf("expected S256 PKCE challenge, got %q", q.Get("code_challenge_method"))
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == StateCookieName {
				return q.Get("state"), c
			}
		}
		t.Fatal("missing OIDC state cookie")
		return "", nil
	}

	// 1. Lazy discovery returns 503 while IdP is unavailable, then recovers automatically.
	rec := httptest.NewRecorder()
	mgr.HandleLogin(rec, httptest.NewRequest(http.MethodGet, "/auth/oidc/login", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when IdP is down, got %d", rec.Code)
	}
	idp.mu.Lock()
	idp.failDiscovery = false
	idp.mu.Unlock()

	// 2. State mismatch (CSRF) rejected with 400.
	state, stateCookie := startLogin()
	badReq := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?code=c1&state=wrong-state", nil)
	badReq.AddCookie(stateCookie)
	badRec := httptest.NewRecorder()
	mgr.HandleCallback(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on state mismatch, got %d", badRec.Code)
	}

	// 3. Nonce mismatch rejected with 401.
	state, stateCookie = startLogin()
	idp.mu.Lock()
	idp.nextNonce = "tampered-nonce"
	idp.mu.Unlock()
	cbReq := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?code=c2&state="+url.QueryEscape(state), nil)
	cbReq.AddCookie(stateCookie)
	cbRec := httptest.NewRecorder()
	mgr.HandleCallback(cbRec, cbReq)
	if cbRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on nonce mismatch, got %d (%s)", cbRec.Code, cbRec.Body.String())
	}

	// 4. Unauthorized user rejected with 403.
	state, stateCookie = startLogin()
	idp.mu.Lock()
	idp.nextClaims = map[string]any{
		"sub":                "intruder",
		"preferred_username": "intruder",
		"email":              "intruder@example.test",
		"groups":             []string{"members"},
	}
	idp.mu.Unlock()
	cbReq = httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?code=c3&state="+url.QueryEscape(state), nil)
	cbReq.AddCookie(stateCookie)
	cbRec = httptest.NewRecorder()
	mgr.HandleCallback(cbRec, cbReq)
	if cbRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed user, got %d", cbRec.Code)
	}

	// 5. Missing required group rejected with 403.
	state, stateCookie = startLogin()
	idp.mu.Lock()
	idp.nextClaims = map[string]any{
		"sub":                "user-1",
		"preferred_username": "listener",
		"email":              "listener@example.test",
		"groups":             []string{"other"},
	}
	idp.mu.Unlock()
	cbReq = httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?code=c4&state="+url.QueryEscape(state), nil)
	cbReq.AddCookie(stateCookie)
	cbRec = httptest.NewRecorder()
	mgr.HandleCallback(cbRec, cbReq)
	if cbRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for missing group, got %d", cbRec.Code)
	}

	// 6. Valid login sets session cookie, SessionFromRequest succeeds, logout clears it.
	state, stateCookie = startLogin()
	idp.mu.Lock()
	idp.nextClaims = map[string]any{
		"sub":                "user-1",
		"preferred_username": "listener",
		"email":              "listener@example.test",
		"groups":             []string{"members"},
	}
	idp.mu.Unlock()
	cbReq = httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?code=c5&state="+url.QueryEscape(state), nil)
	cbReq.AddCookie(stateCookie)
	cbRec = httptest.NewRecorder()
	mgr.HandleCallback(cbRec, cbReq)
	if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "/" {
		t.Fatalf("expected 302 redirect to /, got %d loc=%q body=%s", cbRec.Code, cbRec.Header().Get("Location"), cbRec.Body.String())
	}

	var sessCookie *http.Cookie
	for _, c := range cbRec.Result().Cookies() {
		if c.Name == SessionCookieName {
			sessCookie = c
		}
	}
	if sessCookie == nil || !sessCookie.HttpOnly || sessCookie.Value == "" {
		t.Fatalf("expected HttpOnly session cookie, got %+v", sessCookie)
	}
	checkReq := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	checkReq.AddCookie(sessCookie)
	sess, ok := mgr.SessionFromRequest(checkReq)
	if !ok || sess.Username != "listener" {
		t.Fatalf("expected valid session from cookie, got (%+v, %v)", sess, ok)
	}

	logoutReq := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	logoutReq.AddCookie(sessCookie)
	logoutRec := httptest.NewRecorder()
	mgr.HandleLogout(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on logout, got %d", logoutRec.Code)
	}
	if _, ok := mgr.SessionFromRequest(checkReq); ok {
		t.Fatal("expected session invalidated after logout")
	}
}
