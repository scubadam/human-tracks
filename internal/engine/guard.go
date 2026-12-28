package engine

import (
	"sync"
	"time"
)

type deviceState struct {
	lastTrackKey string
	lastSkipAt   time.Time
	skipTimes    []time.Time
	cooldownTill time.Time
}

// SkipGuard prevents duplicate skips for the same track and trips a temporary
// circuit breaker if too many consecutive rapid skips occur on a device.
type SkipGuard struct {
	mu      sync.Mutex
	nowFn   func() time.Time
	devices map[string]*deviceState
}

func NewSkipGuard() *SkipGuard {
	return &SkipGuard{
		nowFn:   time.Now,
		devices: make(map[string]*deviceState),
	}
}

// AllowSkip decides whether a skip action should execute on deviceID for trackKey.
// Returns (allowed, reason).
func (g *SkipGuard) AllowSkip(deviceID, trackKey string, dedupSeconds, maxConsecutive, cooldownSeconds int) (bool, string) {
	if deviceID == "" {
		deviceID = "default"
	}
	if dedupSeconds <= 0 {
		dedupSeconds = 15
	}
	if maxConsecutive <= 0 {
		maxConsecutive = 5
	}
	if cooldownSeconds <= 0 {
		cooldownSeconds = 60
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	now := g.nowFn()
	st, ok := g.devices[deviceID]
	if !ok {
		st = &deviceState{}
		g.devices[deviceID] = st
	}

	if now.Before(st.cooldownTill) {
		return false, "cooldown_active"
	}

	if trackKey != "" && st.lastTrackKey == trackKey && now.Sub(st.lastSkipAt) < time.Duration(dedupSeconds)*time.Second {
		return false, "duplicate_track_dedup"
	}

	// Keep skips inside a sliding 60-second window.
	cutoff := now.Add(-60 * time.Second)
	kept := st.skipTimes[:0]
	for _, ts := range st.skipTimes {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	st.skipTimes = kept

	if len(st.skipTimes) >= maxConsecutive {
		st.cooldownTill = now.Add(time.Duration(cooldownSeconds) * time.Second)
		st.skipTimes = nil
		return false, "circuit_breaker_triggered"
	}

	st.lastTrackKey = trackKey
	st.lastSkipAt = now
	st.skipTimes = append(st.skipTimes, now)

	// Periodically prune idle device entries to avoid unbounded map growth.
	if len(g.devices) > 256 {
		staleCutoff := now.Add(-15 * time.Minute)
		for id, ds := range g.devices {
			if id != deviceID && ds.lastSkipAt.Before(staleCutoff) && now.After(ds.cooldownTill) {
				delete(g.devices, id)
			}
		}
	}
	return true, "ok"
}
