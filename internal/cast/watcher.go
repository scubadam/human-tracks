package cast

import (
	"context"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/scubadam/human-tracks/internal/config"
	"github.com/scubadam/human-tracks/internal/engine"
	"github.com/scubadam/human-tracks/internal/normalize"
	"github.com/scubadam/human-tracks/internal/store"
)

type DeviceStatus struct {
	ID           string `json:"id"`
	FriendlyName string `json:"friendly_name"`
	Addr         string `json:"addr"`
	Connected    bool   `json:"connected"`
}

type Watcher struct {
	cfg    config.CastConfig
	eng    *engine.Engine
	store  *store.Store
	logger *slog.Logger

	mu      sync.Mutex
	active  map[string]context.CancelFunc
	devices map[string]DeviceStatus
}

func NewWatcher(cfg config.CastConfig, eng *engine.Engine, st *store.Store, logger *slog.Logger) *Watcher {
	if logger == nil {
		logger = slog.Default()
	}
	return &Watcher{
		cfg:     cfg,
		eng:     eng,
		store:   st,
		logger:  logger,
		active:  make(map[string]context.CancelFunc),
		devices: make(map[string]DeviceStatus),
	}
}

func (w *Watcher) Start(ctx context.Context) {
	if !w.cfg.Enabled {
		return
	}
	w.refresh(ctx)
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()
	defer w.stopAll()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.refresh(ctx)
		}
	}
}

func (w *Watcher) Devices() []DeviceStatus {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]DeviceStatus, 0, len(w.devices))
	for _, d := range w.devices {
		out = append(out, d)
	}
	return out
}

func (w *Watcher) refresh(ctx context.Context) {
	var found []DiscoveredDevice
	for _, s := range w.cfg.StaticDevices {
		host, portStr, err := net.SplitHostPort(strings.TrimSpace(s))
		if err != nil {
			continue
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			continue
		}
		found = append(found, DiscoveredDevice{
			ID:           "static-" + host + "-" + portStr,
			FriendlyName: host,
			Host:         host,
			Port:         port,
		})
	}
	if w.cfg.MDNSEnabled {
		if mdnsDevs, err := DiscoverMDNS(ctx, 3*time.Second); err == nil {
			found = append(found, mdnsDevs...)
		} else {
			w.logger.Debug("cast mDNS discovery error", "err", err)
		}
	}

	for _, dev := range found {
		if !w.deviceAllowed(dev) {
			continue
		}
		key := dev.ID
		if key == "" {
			key = dev.Addr()
		}
		w.mu.Lock()
		if _, running := w.active[key]; running {
			w.mu.Unlock()
			continue
		}
		devCtx, cancel := context.WithCancel(ctx)
		w.active[key] = cancel
		w.devices[key] = DeviceStatus{
			ID:           key,
			FriendlyName: dev.FriendlyName,
			Addr:         dev.Addr(),
			Connected:    false,
		}
		w.mu.Unlock()

		go w.superviseDevice(devCtx, key, dev)
	}
}

func (w *Watcher) superviseDevice(ctx context.Context, key string, dev DiscoveredDevice) {
	defer func() {
		w.mu.Lock()
		delete(w.active, key)
		st := w.devices[key]
		st.Connected = false
		w.devices[key] = st
		w.mu.Unlock()
	}()

	poll := time.Duration(w.cfg.PollIntervalSeconds) * time.Second
	if poll <= 0 {
		poll = 15 * time.Second
	}

	var evalWG sync.WaitGroup
	defer evalWG.Wait()
	backoff := 2 * time.Second
	for {
		started := time.Now()
		client := NewClient(dev, w.cfg.OnlyApps, poll, func(cctx context.Context, d DiscoveredDevice, _ string, track engine.TrackInput, skipFn func() error) {
			evalWG.Add(1)
			go func() {
				defer evalWG.Done()
				res := w.eng.Check(cctx, track)
				if res.Verdict != engine.VerdictSkip {
					return
				}
				pol := w.store.Policy()
				trackKey := normalize.ArtistKey(res.Artist) + "::" + strings.ToLower(strings.TrimSpace(res.Title))
				ok, guardReason := w.eng.Guard().AllowSkip(key, trackKey, pol.SkipDedupSeconds, pol.MaxConsecutiveSkips, pol.CooldownSeconds)
				if !ok {
					w.logger.Info("cast skip suppressed by guard", "device", d.FriendlyName, "artist", res.Artist, "reason", guardReason)
					return
				}
				if err := skipFn(); err != nil {
					w.logger.Warn("cast skip failed", "device", d.FriendlyName, "artist", res.Artist, "err", err)
					return
				}
				w.eng.RecordSkipExecuted(track, res)
				w.logger.Info("skipping AI track on Cast speaker", "device", d.FriendlyName, "artist", res.Artist, "title", res.Title, "rule", res.MatchedRule)
			}()
		}, w.logger)
		client.SetOnConnected(func(connected bool) {
			w.mu.Lock()
			st := w.devices[key]
			st.Connected = connected
			w.devices[key] = st
			w.mu.Unlock()
		})

		err := client.Run(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > 60*time.Second {
			backoff = 2 * time.Second
		}
		w.logger.Debug("cast device disconnected, retrying", "device", dev.FriendlyName, "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
			if backoff < 30*time.Second {
				backoff *= 2
			}
		}
	}
}

func (w *Watcher) deviceAllowed(dev DiscoveredDevice) bool {
	name := strings.ToLower(dev.FriendlyName)
	for _, exc := range w.cfg.ExcludeDevices {
		exc = strings.TrimSpace(exc)
		if exc == "" {
			continue
		}
		if strings.EqualFold(exc, name) || strings.Contains(name, strings.ToLower(exc)) {
			return false
		}
	}
	hasInclude := false
	for _, inc := range w.cfg.IncludeDevices {
		inc = strings.TrimSpace(inc)
		if inc == "" {
			continue
		}
		hasInclude = true
		if strings.EqualFold(inc, name) || strings.Contains(name, strings.ToLower(inc)) {
			return true
		}
	}
	return !hasInclude
}

func (w *Watcher) stopAll() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for k, cancel := range w.active {
		cancel()
		delete(w.active, k)
	}
}
