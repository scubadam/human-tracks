package musicbrainz

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultUserAgent = "HumanTracks/0.4.1 (+https://github.com/scubadam/human-tracks)"
	maxResponseBytes = 4 << 20
)

type HumanEvidence struct {
	Found         bool   `json:"found"`
	MBID          string `json:"mbid,omitempty"`
	MatchedName   string `json:"matched_name,omitempty"`
	EarliestYear  int    `json:"earliest_year,omitempty"`
	HasHumanLinks bool   `json:"has_human_links"`
	AITagged      bool   `json:"ai_tagged,omitempty"`
}

type Client struct {
	baseURL          string
	httpClient       *http.Client
	minGap           time.Duration
	maxRetryAttempts int
	retryBaseDelay   time.Duration

	mu      sync.Mutex
	lastReq time.Time
}

func NewClient(baseURL string, timeout time.Duration, minGap time.Duration) *Client {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = "https://musicbrainz.org"
	}
	if timeout <= 0 {
		timeout = 2500 * time.Millisecond
	}
	return &Client{
		baseURL:          strings.TrimRight(baseURL, "/"),
		httpClient:       &http.Client{Timeout: timeout},
		minGap:           minGap,
		maxRetryAttempts: 2,
		retryBaseDelay:   1500 * time.Millisecond,
	}
}

func (c *Client) SetRetryConfig(maxAttempts int, baseDelay time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	c.maxRetryAttempts = maxAttempts
	c.retryBaseDelay = baseDelay
}

func (c *Client) waitRateLimit(ctx context.Context) error {
	if c.minGap <= 0 {
		return nil
	}
	c.mu.Lock()
	now := time.Now()
	next := c.lastReq.Add(c.minGap)
	if now.Before(next) {
		wait := time.Until(next)
		c.lastReq = next
		c.mu.Unlock()
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
	c.lastReq = now
	c.mu.Unlock()
	return nil
}

type mbTag struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type searchResponse struct {
	Artists []struct {
		ID             string `json:"id"`
		Name           string `json:"name"`
		Score          int    `json:"score"`
		Disambiguation string `json:"disambiguation"`
		LifeSpan       struct {
			Begin string `json:"begin"`
		} `json:"life-span"`
		Tags []mbTag `json:"tags"`
	} `json:"artists"`
}

type releaseGroupsResponse struct {
	ReleaseGroups []struct {
		FirstReleaseDate string `json:"first-release-date"`
	} `json:"release-groups"`
}

type artistDetailResponse struct {
	Disambiguation string  `json:"disambiguation"`
	Tags           []mbTag `json:"tags"`
	Relations      []struct {
		URL struct {
			Resource string `json:"resource"`
		} `json:"url"`
	} `json:"relations"`
}

func (c *Client) LookupArtist(ctx context.Context, artist string) (HumanEvidence, error) {
	escaped := strings.ReplaceAll(strings.TrimSpace(artist), `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	if escaped == "" {
		return HumanEvidence{}, nil
	}
	q := url.QueryEscape(fmt.Sprintf(`artist:"%s"`, escaped))
	var sr searchResponse
	if err := c.getJSON(ctx, "/ws/2/artist/?query="+q+"&fmt=json&limit=5", &sr); err != nil {
		return HumanEvidence{}, err
	}

	target := strings.ToLower(strings.TrimSpace(artist))
	var bestMBID, bestName, aiMBID, aiName string
	earliest := 0
	for _, a := range sr.Artists {
		if a.Score < 95 || strings.ToLower(strings.TrimSpace(a.Name)) != target {
			continue
		}
		if isAITagged(a.Disambiguation, a.Tags) {
			if aiMBID == "" {
				aiMBID = a.ID
				aiName = a.Name
			}
			continue
		}
		y := parseYear(a.LifeSpan.Begin)
		if bestMBID == "" || (y > 0 && (earliest == 0 || y < earliest)) {
			bestMBID = a.ID
			bestName = a.Name
			earliest = y
		}
	}
	if bestMBID == "" {
		if aiMBID != "" {
			return HumanEvidence{
				Found:       true,
				MBID:        aiMBID,
				MatchedName: aiName,
				AITagged:    true,
			}, nil
		}
		return HumanEvidence{}, nil
	}

	ev := HumanEvidence{
		Found:        true,
		MBID:         bestMBID,
		MatchedName:  bestName,
		EarliestYear: earliest,
	}

	// Best-effort release-group earliest year if life-span.begin was absent or recent.
	if ev.EarliestYear == 0 || ev.EarliestYear >= 2023 {
		var rg releaseGroupsResponse
		if err := c.getJSON(ctx, "/ws/2/release-group?artist="+url.QueryEscape(bestMBID)+"&fmt=json&limit=25", &rg); err == nil {
			for _, g := range rg.ReleaseGroups {
				if y := parseYear(g.FirstReleaseDate); y > 0 && (ev.EarliestYear == 0 || y < ev.EarliestYear) {
					ev.EarliestYear = y
				}
			}
		}
	}

	// Best-effort URL relations & tags check for established human music platforms (strict hostname match).
	var detail artistDetailResponse
	if err := c.getJSON(ctx, "/ws/2/artist/"+url.QueryEscape(bestMBID)+"?inc=url-rels+tags&fmt=json", &detail); err == nil {
		if isAITagged(detail.Disambiguation, detail.Tags) {
			return HumanEvidence{
				Found:       true,
				MBID:        bestMBID,
				MatchedName: bestName,
				AITagged:    true,
			}, nil
		}
		for _, rel := range detail.Relations {
			if isTrustedHumanHost(rel.URL.Resource) {
				ev.HasHumanLinks = true
				break
			}
		}
	}

	return ev, nil
}

var (
	aiTagSet = map[string]struct{}{
		"ai":                      {},
		"ai generated":            {},
		"ai-generated":            {},
		"ai music":                {},
		"ai-music":                {},
		"ai slop":                 {},
		"ai-slop":                 {},
		"ai artist":               {},
		"ai-artist":               {},
		"ai band":                 {},
		"ai-band":                 {},
		"ai vocals":               {},
		"ai-vocals":               {},
		"artificial intelligence": {},
		"generative ai":           {},
		"generative-ai":           {},
		"suno":                    {},
		"suno ai":                 {},
		"udio":                    {},
		"udio ai":                 {},
	}
	aiDisambiguationRe = regexp.MustCompile(`(?i)\b(ai[- ]?(generated|artist|band|music|slop|character|project|singer|vocals|virtual)|artificial intelligence|generative ai|suno|udio)\b`)
)

func isAITagged(disambiguation string, tags []mbTag) bool {
	if strings.TrimSpace(disambiguation) != "" && aiDisambiguationRe.MatchString(disambiguation) {
		return true
	}
	for _, tag := range tags {
		if tag.Count <= 0 {
			continue
		}
		if _, ok := aiTagSet[strings.ToLower(strings.TrimSpace(tag.Name))]; ok {
			return true
		}
	}
	return false
}

func isTrustedHumanHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	for _, domain := range []string{"bandcamp.com", "discogs.com", "setlist.fm", "songkick.com", "bandsintown.com"} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

func (c *Client) getJSON(ctx context.Context, path string, out any) error {
	c.mu.Lock()
	attempts := c.maxRetryAttempts
	baseDelay := c.retryBaseDelay
	c.mu.Unlock()
	if attempts < 1 {
		attempts = 1
	}

	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := c.waitRateLimit(ctx); err != nil {
			return err
		}
		retryWait, retryable, err := c.doGetJSONOnce(ctx, path, out, attempt, baseDelay)
		if err == nil {
			return nil
		}
		lastErr = err
		if !retryable || attempt >= attempts {
			return err
		}
		if retryWait > 0 {
			timer := time.NewTimer(retryWait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	return lastErr
}

func (c *Client) doGetJSONOnce(ctx context.Context, path string, out any, attempt int, baseDelay time.Duration) (time.Duration, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return 0, false, err
	}
	req.Header.Set("User-Agent", defaultUserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() == nil {
			var wait time.Duration
			if baseDelay > 0 {
				wait = baseDelay * time.Duration(attempt)
			}
			return wait, true, err
		}
		return 0, false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		return 0, false, json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(out)
	}
	if resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusTooManyRequests {
		var wait time.Duration
		if baseDelay > 0 {
			if sec, err := strconv.ParseInt(strings.TrimSpace(resp.Header.Get("Retry-After")), 10, 64); err == nil && sec > 0 {
				if sec > 5 {
					sec = 5
				}
				wait = time.Duration(sec) * time.Second
			} else {
				wait = baseDelay * time.Duration(attempt)
			}
		}
		return wait, true, fmt.Errorf("musicbrainz HTTP %d", resp.StatusCode)
	}
	return 0, false, fmt.Errorf("musicbrainz HTTP %d", resp.StatusCode)
}

func parseYear(date string) int {
	date = strings.TrimSpace(date)
	if len(date) < 4 {
		return 0
	}
	y, err := strconv.Atoi(date[:4])
	if err != nil || y < 1900 || y > 2100 {
		return 0
	}
	return y
}
