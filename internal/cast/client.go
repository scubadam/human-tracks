package cast

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/scubadam/human-tracks/internal/engine"
	"github.com/scubadam/human-tracks/internal/normalize"
)

const senderID = "sender-human-tracks"

type TrackEventHandler func(ctx context.Context, device DiscoveredDevice, appName string, track engine.TrackInput, skip func() error)

type Client struct {
	device       DiscoveredDevice
	onlyApps     []string
	onTrack      TrackEventHandler
	onConnected  func(bool)
	pollInterval time.Duration
	logger       *slog.Logger

	reqID atomic.Int64

	writeMu         sync.Mutex
	conn            net.Conn
	stateMu         sync.Mutex
	transportID     string
	activeApp       string
	lastTrackKey    string
	mediaSessionID  int64
	hasMediaSession bool
}

func NewClient(device DiscoveredDevice, onlyApps []string, pollInterval time.Duration, onTrack TrackEventHandler, logger *slog.Logger) *Client {
	if logger == nil {
		logger = slog.Default()
	}
	if pollInterval <= 0 {
		pollInterval = 15 * time.Second
	}
	return &Client{
		device:       device,
		onlyApps:     onlyApps,
		pollInterval: pollInterval,
		onTrack:      onTrack,
		logger:       logger,
	}
}

func (c *Client) SetOnConnected(fn func(bool)) {
	c.onConnected = fn
}

func (c *Client) resetSessionState() {
	c.stateMu.Lock()
	c.transportID = ""
	c.activeApp = ""
	c.lastTrackKey = ""
	c.mediaSessionID = 0
	c.hasMediaSession = false
	c.stateMu.Unlock()
}

// Run connects to the Cast device via TLS CastV2 and monitors playback until ctx is cancelled.
func (c *Client) Run(ctx context.Context) error {
	c.resetSessionState()

	dialer := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 8 * time.Second},
		Config: &tls.Config{
			// Required by CastV2: Google Home/Chromecast devices present self-signed ephemeral certs
			// without IP SANs on TCP port 8009.
			InsecureSkipVerify: true, //nolint:gosec
			MinVersion:         tls.VersionTLS12,
		},
	}

	conn, err := dialer.DialContext(ctx, "tcp", c.device.Addr())
	if err != nil {
		return fmt.Errorf("dial cast %s: %w", c.device.Addr(), err)
	}
	c.writeMu.Lock()
	c.conn = conn
	c.writeMu.Unlock()
	if c.onConnected != nil {
		c.onConnected(true)
	}
	defer func() {
		if c.onConnected != nil {
			c.onConnected(false)
		}
		_ = conn.Close()
		c.writeMu.Lock()
		c.conn = nil
		c.writeMu.Unlock()
	}()

	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})
	defer stopCancel()

	if err := c.sendJSON("receiver-0", NamespaceConnection, map[string]any{"type": "CONNECT"}); err != nil {
		return err
	}
	if err := c.sendJSON("receiver-0", NamespaceReceiver, map[string]any{
		"type":      "GET_STATUS",
		"requestId": c.reqID.Add(1),
	}); err != nil {
		return err
	}

	pollDone := make(chan struct{})
	defer close(pollDone)
	go func() {
		hbInterval := 5 * time.Second
		if c.pollInterval < hbInterval {
			hbInterval = c.pollInterval
		}
		hbTicker := time.NewTicker(hbInterval)
		defer hbTicker.Stop()
		mediaTicker := time.NewTicker(c.pollInterval)
		defer mediaTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-pollDone:
				return
			case <-hbTicker.C:
				_ = c.sendJSON("receiver-0", NamespaceHeartbeat, map[string]any{"type": "PING"})
			case <-mediaTicker.C:
				c.stateMu.Lock()
				tid := c.transportID
				c.stateMu.Unlock()
				if tid != "" {
					_ = c.sendJSON(tid, NamespaceMedia, map[string]any{
						"type":      "GET_STATUS",
						"requestId": c.reqID.Add(1),
					})
				}
			}
		}
	}()

	readTimeout := c.pollInterval*3 + 15*time.Second
	for {
		_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
		msg, err := ReadFrame(conn)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("read cast %s: %w", c.device.Addr(), err)
		}
		c.handleMessage(ctx, msg)
	}
}

func (c *Client) handleMessage(ctx context.Context, msg CastMessage) {
	switch msg.Namespace {
	case NamespaceHeartbeat:
		var hb struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(msg.PayloadUTF8), &hb) == nil && hb.Type == "PING" {
			_ = c.sendJSON("receiver-0", NamespaceHeartbeat, map[string]any{"type": "PONG"})
		}

	case NamespaceReceiver:
		c.handleReceiverStatus(msg.PayloadUTF8)

	case NamespaceMedia:
		c.handleMediaStatus(ctx, msg.PayloadUTF8)
	}
}

func (c *Client) handleReceiverStatus(payload string) {
	var rs struct {
		Type   string `json:"type"`
		Status struct {
			Applications []struct {
				DisplayName string `json:"displayName"`
				TransportID string `json:"transportId"`
			} `json:"applications"`
		} `json:"status"`
	}
	if err := json.Unmarshal([]byte(payload), &rs); err != nil || rs.Type != "RECEIVER_STATUS" {
		return
	}
	if len(rs.Status.Applications) == 0 {
		c.resetSessionState()
		return
	}
	app := rs.Status.Applications[0]
	if !appAllowed(app.DisplayName, c.onlyApps) {
		c.stateMu.Lock()
		c.activeApp = app.DisplayName
		c.transportID = ""
		c.hasMediaSession = false
		c.lastTrackKey = ""
		c.stateMu.Unlock()
		return
	}

	c.stateMu.Lock()
	c.activeApp = app.DisplayName
	attach := app.TransportID != "" && app.TransportID != c.transportID
	if attach {
		c.transportID = app.TransportID
		c.lastTrackKey = ""
	}
	tid := app.TransportID
	c.stateMu.Unlock()

	if attach {
		_ = c.sendJSON(tid, NamespaceConnection, map[string]any{"type": "CONNECT"})
		_ = c.sendJSON(tid, NamespaceMedia, map[string]any{
			"type":      "GET_STATUS",
			"requestId": c.reqID.Add(1),
		})
	}
}

func (c *Client) handleMediaStatus(ctx context.Context, payload string) {
	var ms struct {
		Type   string `json:"type"`
		Status []struct {
			MediaSessionID int64  `json:"mediaSessionId"`
			PlayerState    string `json:"playerState"`
			Media          *struct {
				Metadata struct {
					Title     string `json:"title"`
					Artist    string `json:"artist"`
					AlbumName string `json:"albumName"`
					Subtitle  string `json:"subtitle"`
				} `json:"metadata"`
			} `json:"media"`
		} `json:"status"`
	}
	if err := json.Unmarshal([]byte(payload), &ms); err != nil || ms.Type != "MEDIA_STATUS" {
		return
	}
	if len(ms.Status) == 0 {
		c.stateMu.Lock()
		c.hasMediaSession = false
		c.lastTrackKey = ""
		c.stateMu.Unlock()
		return
	}
	st := ms.Status[0]
	if st.PlayerState == "IDLE" || st.PlayerState == "PAUSED" {
		c.stateMu.Lock()
		c.mediaSessionID = st.MediaSessionID
		c.hasMediaSession = st.PlayerState != "IDLE"
		c.lastTrackKey = ""
		c.stateMu.Unlock()
		return
	}
	if st.PlayerState != "PLAYING" && st.PlayerState != "BUFFERING" {
		return
	}
	if st.Media == nil {
		return
	}

	md := st.Media.Metadata
	primary, _, inferredTitle := normalize.SplitArtists(md.Artist, md.Title, md.Subtitle)
	if primary == "" && inferredTitle == "" {
		return
	}
	trackKey := normalize.ArtistKey(primary) + "::" + strings.ToLower(strings.TrimSpace(inferredTitle))

	c.stateMu.Lock()
	c.mediaSessionID = st.MediaSessionID
	c.hasMediaSession = true
	if trackKey == c.lastTrackKey {
		c.stateMu.Unlock()
		return
	}
	c.lastTrackKey = trackKey
	appName := c.activeApp
	c.stateMu.Unlock()

	if c.onTrack == nil {
		return
	}
	skipFn := func() error {
		// Abort if playback moved on to a different track while evaluating asynchronously.
		c.stateMu.Lock()
		currentKey := c.lastTrackKey
		c.stateMu.Unlock()
		if currentKey != trackKey {
			return fmt.Errorf("track changed during evaluation")
		}
		return c.SkipNext()
	}
	c.onTrack(ctx, c.device, appName, engine.TrackInput{
		Artist:     md.Artist,
		Title:      md.Title,
		Album:      md.AlbumName,
		Subtitle:   md.Subtitle,
		Source:     "cast",
		DeviceName: c.device.FriendlyName,
	}, skipFn)
}

// SkipNext dispatches CastV2 QUEUE_UPDATE jump:1 to advance to the next track.
func (c *Client) SkipNext() error {
	c.stateMu.Lock()
	tid := c.transportID
	sid := c.mediaSessionID
	hasSession := c.hasMediaSession
	c.stateMu.Unlock()
	if tid == "" || !hasSession {
		return fmt.Errorf("no active media session")
	}
	return c.sendJSON(tid, NamespaceMedia, map[string]any{
		"type":           "QUEUE_UPDATE",
		"jump":           1,
		"mediaSessionId": sid,
		"requestId":      c.reqID.Add(1),
	})
}

func (c *Client) sendJSON(destID, namespace string, body map[string]any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.conn == nil {
		return fmt.Errorf("cast connection closed")
	}
	return WriteFrame(c.conn, CastMessage{
		ProtocolVersion: ProtocolVersionCastV2,
		SourceID:        senderID,
		DestinationID:   destID,
		Namespace:       namespace,
		PayloadType:     PayloadTypeString,
		PayloadUTF8:     string(raw),
	})
}

func appAllowed(appName string, allowList []string) bool {
	if len(allowList) == 0 {
		return true
	}
	name := strings.ToLower(strings.TrimSpace(appName))
	hasAllow := false
	for _, a := range allowList {
		a = strings.ToLower(strings.TrimSpace(a))
		if a == "" {
			continue
		}
		hasAllow = true
		if a == name || strings.Contains(name, a) {
			return true
		}
	}
	return !hasAllow
}
