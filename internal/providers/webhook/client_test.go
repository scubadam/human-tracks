package webhook

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCheckWebhook(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.Artist == "Bot Orchestra" {
			_ = json.NewEncoder(w).Encode(Response{Verdict: "skip", Reason: "custom llm classifier"})
			return
		}
		_ = json.NewEncoder(w).Encode(Response{Verdict: "allow", Reason: "verified local label"})
	}))
	defer srv.Close()

	c := NewClient(srv.URL, 2*time.Second)
	res, err := c.Check(context.Background(), Request{Artist: "Bot Orchestra", Title: "Song 1"})
	if err != nil {
		t.Fatalf("Check error = %v", err)
	}
	if res.Verdict != "skip" || res.Reason != "custom llm classifier" {
		t.Fatalf("unexpected response: %+v", res)
	}
}
