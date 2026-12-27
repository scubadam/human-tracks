package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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
}
