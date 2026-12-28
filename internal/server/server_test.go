package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/scubadam/human-tracks/internal/auth"
	"github.com/scubadam/human-tracks/internal/config"
	"github.com/scubadam/human-tracks/internal/engine"
	"github.com/scubadam/human-tracks/internal/feeds"
	"github.com/scubadam/human-tracks/internal/store"
)

func TestAPIAuthCheckAndAllowOverride(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	cfg.Policy.Mode = config.ModeBlocklist

	st, err := store.Open(cfg.DataDir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	idx := feeds.NewIndex(nil, nil)
	idx.ReplaceFeed("mock", []feeds.Entry{{Name: "Synth Spam", Score: 10}}, time.Now().UTC())
	eng := engine.New(st, idx, nil, nil, nil)

	srv := New("secret-test-token", st, idx, eng, nil, nil, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// /healthz is always open.
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz failed: err=%v status=%v", err, resp)
	}
	_ = resp.Body.Close()

	// /api/v1/status requires bearer token when configured.
	resp, err = http.Get(ts.URL + "/api/v1/status")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got err=%v status=%d", err, resp.StatusCode)
	}
	_ = resp.Body.Close()

	doReq := func(method, path string, body any) *http.Response {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req, _ := http.NewRequest(method, ts.URL+path, &buf)
		req.Header.Set("Authorization", "Bearer secret-test-token")
		req.Header.Set("Content-Type", "application/json")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	// Check blocked artist -> SKIP.
	r := doReq(http.MethodPost, "/api/v1/check", map[string]string{"artist": "Synth Spam", "title": "Loop 1"})
	var vr engine.VerdictResult
	_ = json.NewDecoder(r.Body).Decode(&vr)
	_ = r.Body.Close()
	if vr.Verdict != engine.VerdictSkip {
		t.Fatalf("expected SKIP, got %+v", vr)
	}

	// Override via allowlist -> ALLOW.
	r = doReq(http.MethodPost, "/api/v1/lists/allow", map[string]string{"kind": "artist", "value": "Synth Spam"})
	_ = r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("allowlist POST status = %d", r.StatusCode)
	}

	r = doReq(http.MethodPost, "/api/v1/check", map[string]string{"artist": "Synth Spam", "title": "Loop 1"})
	vr = engine.VerdictResult{}
	_ = json.NewDecoder(r.Body).Decode(&vr)
	_ = r.Body.Close()
	if vr.Verdict != engine.VerdictAllow || vr.MatchedRule != "user_allowlist" {
		t.Fatalf("expected user_allowlist ALLOW after override, got %+v", vr)
	}

	// Reject non-JSON Content-Type (CSRF hardening).
	badCTReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/check", bytes.NewBufferString(`{"artist":"x"}`))
	badCTReq.Header.Set("Authorization", "Bearer secret-test-token")
	badCTReq.Header.Set("Content-Type", "text/plain")
	badCTResp, err := http.DefaultClient.Do(badCTReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = badCTResp.Body.Close()
	if badCTResp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for text/plain Content-Type, got %d", badCTResp.StatusCode)
	}

	// Reject cross-origin state-changing request via CrossOriginProtection.
	csrfReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/check", bytes.NewBufferString(`{"artist":"x"}`))
	csrfReq.Header.Set("Authorization", "Bearer secret-test-token")
	csrfReq.Header.Set("Content-Type", "application/json")
	csrfReq.Header.Set("Sec-Fetch-Site", "cross-site")
	csrfResp, err := http.DefaultClient.Do(csrfReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = csrfResp.Body.Close()
	if csrfResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site POST, got %d", csrfResp.StatusCode)
	}

	// Verify hardened CSP directive present.
	if csp := csrfResp.Header.Get("Content-Security-Policy"); csp == "" || !bytes.Contains([]byte(csp), []byte("base-uri 'none'")) {
		t.Fatalf("expected hardened CSP with base-uri 'none', got %q", csp)
	}
}

func TestOIDCSessionAPIKeysAndLogout(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	cfg.Policy.Mode = config.ModeBlocklist
	cfg.OIDC = config.OIDCConfig{
		Enabled:      true,
		IssuerURL:    "https://id.example.test",
		ClientID:     "ht-client",
		RedirectURL:  "https://app.example.test/auth/oidc/callback",
		ProviderName: "Pocket ID",
		SessionHours: 24,
	}

	st, err := store.Open(cfg.DataDir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	idx := feeds.NewIndex(nil, nil)
	eng := engine.New(st, idx, nil, nil, nil)
	srv := New("", st, idx, eng, nil, nil, nil)
	srv.SetOIDC(auth.NewOIDCManager(cfg.OIDC, st, nil))

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Unauthenticated /auth/info reports OIDC required.
	infoResp, err := http.Get(ts.URL + "/auth/info")
	if err != nil || infoResp.StatusCode != http.StatusOK {
		t.Fatalf("/auth/info failed: err=%v status=%d", err, infoResp.StatusCode)
	}
	var info map[string]any
	_ = json.NewDecoder(infoResp.Body).Decode(&info)
	_ = infoResp.Body.Close()
	if info["auth_required"] != true || info["authenticated"] != false || info["oidc_enabled"] != true {
		t.Fatalf("unexpected unauth /auth/info: %+v", info)
	}

	// API rejects unauthenticated access.
	unauthResp, err := http.Get(ts.URL + "/api/v1/status")
	if err != nil || unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without session or key, got err=%v status=%d", err, unauthResp.StatusCode)
	}
	_ = unauthResp.Body.Close()

	// Create session cookie directly in store (full OIDC exchange tested in internal/auth).
	sessTok, err := st.CreateSession("sub-1", "tester", "tester@example.test", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	sessCookie := &http.Cookie{Name: auth.SessionCookieName, Value: sessTok}

	// Create an API key using the session cookie.
	createReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/keys", bytes.NewBufferString(`{"name":"Phone App"}`))
	createReq.AddCookie(sessCookie)
	createReq.Header.Set("Content-Type", "application/json")
	createResp, err := http.DefaultClient.Do(createReq)
	if err != nil || createResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 creating key, got err=%v status=%d", err, createResp.StatusCode)
	}
	var created struct {
		Key   store.APIKey `json:"key"`
		Token string       `json:"token"`
	}
	_ = json.NewDecoder(createResp.Body).Decode(&created)
	_ = createResp.Body.Close()
	if created.Key.CreatedBy != "tester" || created.Token == "" {
		t.Fatalf("unexpected created key payload: %+v", created)
	}

	// Use generated Bearer API key to call /api/v1/check.
	checkReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/check", bytes.NewBufferString(`{"artist":"Indy Band"}`))
	checkReq.Header.Set("Authorization", "Bearer "+created.Token)
	checkReq.Header.Set("Content-Type", "application/json")
	checkResp, err := http.DefaultClient.Do(checkReq)
	if err != nil || checkResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with generated API key, got err=%v status=%d", err, checkResp.StatusCode)
	}
	_ = checkResp.Body.Close()

	// Revoke key -> subsequent request gets 401.
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/keys/"+created.Key.ID, nil)
	delReq.AddCookie(sessCookie)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil || delResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 revoking key, got err=%v status=%d", err, delResp.StatusCode)
	}
	_ = delResp.Body.Close()

	revokedReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/check", bytes.NewBufferString(`{"artist":"Indy Band"}`))
	revokedReq.Header.Set("Authorization", "Bearer "+created.Token)
	revokedReq.Header.Set("Content-Type", "application/json")
	revokedResp, err := http.DefaultClient.Do(revokedReq)
	if err != nil || revokedResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 with revoked API key, got err=%v status=%d", err, revokedResp.StatusCode)
	}
	_ = revokedResp.Body.Close()

	// Cross-site logout blocked by CrossOriginProtection.
	badLogout, _ := http.NewRequest(http.MethodPost, ts.URL+"/auth/logout", nil)
	badLogout.AddCookie(sessCookie)
	badLogout.Header.Set("Sec-Fetch-Site", "cross-site")
	badLogoutResp, err := http.DefaultClient.Do(badLogout)
	if err != nil || badLogoutResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-site logout, got err=%v status=%d", err, badLogoutResp.StatusCode)
	}
	_ = badLogoutResp.Body.Close()

	// Same-origin logout invalidates session.
	logoutReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/auth/logout", nil)
	logoutReq.AddCookie(sessCookie)
	logoutResp, err := http.DefaultClient.Do(logoutReq)
	if err != nil || logoutResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on logout, got err=%v status=%d", err, logoutResp.StatusCode)
	}
	_ = logoutResp.Body.Close()

	afterLogout, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/status", nil)
	afterLogout.AddCookie(sessCookie)
	afterResp, err := http.DefaultClient.Do(afterLogout)
	if err != nil || afterResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got err=%v status=%d", err, afterResp.StatusCode)
	}
	_ = afterResp.Body.Close()
}
