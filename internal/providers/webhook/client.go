package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const maxWebhookResponseBytes = 256 << 10

type Request struct {
	Artist    string `json:"artist"`
	Title     string `json:"title,omitempty"`
	Album     string `json:"album,omitempty"`
	ChannelID string `json:"channel_id,omitempty"`
	Source    string `json:"source,omitempty"`
}

type Response struct {
	Verdict string `json:"verdict"` // allow | skip | unknown
	Reason  string `json:"reason,omitempty"`
}

type Client struct {
	url        string
	httpClient *http.Client
}

func NewClient(url string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 2000 * time.Millisecond
	}
	return &Client{
		url:        strings.TrimSpace(url),
		httpClient: &http.Client{Timeout: timeout},
	}
}

func (c *Client) Check(ctx context.Context, reqBody Request) (Response, error) {
	if c.url == "" {
		return Response{Verdict: "unknown"}, nil
	}
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return Response{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(raw))
	if err != nil {
		return Response{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "HumanTracks/0.4.1")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Response{}, fmt.Errorf("webhook HTTP %d", resp.StatusCode)
	}
	var out Response
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxWebhookResponseBytes)).Decode(&out); err != nil {
		return Response{}, err
	}
	out.Verdict = strings.ToLower(strings.TrimSpace(out.Verdict))
	return out, nil
}
