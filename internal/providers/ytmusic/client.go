package ytmusic

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const maxYTResponseBytes = 4 << 20

var (
	yearRe        = regexp.MustCompile(`\b(19\d{2}|20\d{2})\b`)
	channelIDRe   = regexp.MustCompile(`^UC[A-Za-z0-9_-]{14,}$`)
	aiDiscloseRe  = regexp.MustCompile(`(?i)\b(fully gen ai|ai[- ]generated|made with suno|made with udio|suno ai|udio ai|created with ai)\b`)
)

type ChannelMetadata struct {
	ChannelID           string `json:"channel_id,omitempty"`
	Handle              string `json:"handle,omitempty"`
	Name                string `json:"name,omitempty"`
	Description         string `json:"description,omitempty"`
	ReleaseCount        int    `json:"release_count"`
	EarliestReleaseYear int    `json:"earliest_release_year,omitempty"`
	HasAIDisclosure     bool   `json:"has_ai_disclosure"`
}

type Client struct {
	baseURL    string
	httpClient *http.Client
}

func NewClient(baseURL string, timeout time.Duration) *Client {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = "https://music.youtube.com"
	}
	if timeout <= 0 {
		timeout = 2500 * time.Millisecond
	}
	return &Client{
		baseURL:    strings.TrimRight(baseURL, "/"),
		httpClient: &http.Client{Timeout: timeout},
	}
}

func ytContext() map[string]any {
	return map[string]any{
		"client": map[string]any{
			"clientName":    "WEB_REMIX",
			"clientVersion": "1.20260101.01.00",
			"hl":            "en",
			"gl":            "US",
		},
	}
}

// LookupArtist performs an unauthenticated read-only metadata lookup against YouTube Music's
// public WEB_REMIX endpoints. It degrades gracefully to an empty struct if upstream schema changes.
func (c *Client) LookupArtist(ctx context.Context, artist string) (ChannelMetadata, error) {
	artist = strings.TrimSpace(artist)
	if artist == "" {
		return ChannelMetadata{}, nil
	}

	var searchResp map[string]any
	if err := c.postJSON(ctx, "/youtubei/v1/search?prettyPrint=false", map[string]any{
		"context": ytContext(),
		"query":   artist,
		"params":  "EgWKAQIgAWoKEAkQBRAKEAMQBA==", // Artists filter (raw base64)
	}, &searchResp); err != nil {
		return ChannelMetadata{}, err
	}

	meta := extractSearchArtist(searchResp, artist)
	if meta.ChannelID == "" {
		return meta, nil
	}

	var browseResp map[string]any
	if err := c.postJSON(ctx, "/youtubei/v1/browse?prettyPrint=false", map[string]any{
		"context":  ytContext(),
		"browseId": meta.ChannelID,
	}, &browseResp); err == nil {
		enrichFromBrowse(browseResp, &meta)
	}

	if aiDiscloseRe.MatchString(meta.Description) {
		meta.HasAIDisclosure = true
	}
	return meta, nil
}

func (c *Client) postJSON(ctx context.Context, path string, payload any, out any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; HumanTracks/0.1.0; +https://github.com/scubadam/human-tracks)")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ytmusic HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxYTResponseBytes)).Decode(out)
}

func extractSearchArtist(doc map[string]any, wantName string) ChannelMetadata {
	want := strings.ToLower(strings.TrimSpace(wantName))
	var found ChannelMetadata
	walkObjects(doc, func(m map[string]any) bool {
		nav, ok := m["navigationEndpoint"].(map[string]any)
		if !ok {
			return false
		}
		browse, ok := nav["browseEndpoint"].(map[string]any)
		if !ok {
			return false
		}
		bid, _ := browse["browseId"].(string)
		if !channelIDRe.MatchString(bid) {
			return false
		}
		name := extractFirstText(m)
		if name == "" {
			return false
		}
		if strings.ToLower(strings.TrimSpace(name)) == want {
			found = ChannelMetadata{
				ChannelID: bid,
				Name:      name,
			}
			return true
		}
		if found.ChannelID == "" {
			found = ChannelMetadata{
				ChannelID: bid,
				Name:      name,
			}
		}
		return false
	})
	return found
}

func enrichFromBrowse(doc map[string]any, meta *ChannelMetadata) {
	walkObjects(doc, func(m map[string]any) bool {
		if header, ok := m["musicImmersiveHeaderRenderer"].(map[string]any); ok {
			if desc := extractRunsText(header["description"]); desc != "" {
				meta.Description = desc
			}
		}
		if header, ok := m["musicVisualHeaderRenderer"].(map[string]any); ok {
			if desc := extractRunsText(header["description"]); desc != "" && meta.Description == "" {
				meta.Description = desc
			}
		}
		if about, ok := m["channelAboutFullMetadataRenderer"].(map[string]any); ok {
			if desc := extractRunsText(about["description"]); desc != "" {
				meta.Description = desc
			}
		}
		if handle, ok := m["canonicalChannelUrl"].(string); ok {
			if idx := strings.Index(handle, "/@"); idx >= 0 {
				meta.Handle = "@" + strings.Split(handle[idx+2:], "/")[0]
			}
		}
		if shelf, ok := m["musicCarouselShelfRenderer"].(map[string]any); ok {
			if !isReleaseShelf(shelf) {
				return false
			}
			if contents, ok := shelf["contents"].([]any); ok {
				for _, item := range contents {
					im, ok := item.(map[string]any)
					if !ok {
						continue
					}
					if twoRow, ok := im["musicTwoRowItemRenderer"].(map[string]any); ok {
						meta.ReleaseCount++
						sub := extractRunsText(twoRow["subtitle"])
						for _, ym := range yearRe.FindAllString(sub, -1) {
							if y, err := strconv.Atoi(ym); err == nil && y >= 1950 && y <= 2100 {
								if meta.EarliestReleaseYear == 0 || y < meta.EarliestReleaseYear {
									meta.EarliestReleaseYear = y
								}
							}
						}
					}
				}
			}
		}
		return false
	})
}

func isReleaseShelf(shelf map[string]any) bool {
	hdr, ok := shelf["header"].(map[string]any)
	if !ok {
		// Allow headerless shelves used in minimal fixtures/tests.
		return true
	}
	title := strings.ToLower(extractRunsText(hdr))
	if title == "" {
		return true
	}
	return strings.Contains(title, "album") || strings.Contains(title, "single") || strings.Contains(title, "ep")
}

func walkObjects(v any, fn func(map[string]any) bool) bool {
	switch cur := v.(type) {
	case map[string]any:
		if fn(cur) {
			return true
		}
		keys := make([]string, 0, len(cur))
		for k := range cur {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if walkObjects(cur[k], fn) {
				return true
			}
		}
	case []any:
		for _, child := range cur {
			if walkObjects(child, fn) {
				return true
			}
		}
	}
	return false
}

func extractFirstText(m map[string]any) string {
	if s := extractRunsText(m["title"]); s != "" {
		return s
	}
	if s := extractRunsText(m["text"]); s != "" {
		return s
	}
	if flex, ok := m["flexColumns"].([]any); ok && len(flex) > 0 {
		if fm, ok := flex[0].(map[string]any); ok {
			if col, ok := fm["musicResponsiveListItemFlexColumnRenderer"].(map[string]any); ok {
				return extractRunsText(col["text"])
			}
		}
	}
	return ""
}

func extractRunsText(v any) string {
	switch cur := v.(type) {
	case string:
		return strings.TrimSpace(cur)
	case map[string]any:
		if simple, ok := cur["simpleText"].(string); ok {
			return strings.TrimSpace(simple)
		}
		if runs, ok := cur["runs"].([]any); ok {
			var b strings.Builder
			for _, r := range runs {
				if rm, ok := r.(map[string]any); ok {
					if t, ok := rm["text"].(string); ok {
						b.WriteString(t)
					}
				}
			}
			return strings.TrimSpace(b.String())
		}
	}
	return ""
}
