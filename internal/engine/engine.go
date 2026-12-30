package engine

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/scubadam/human-tracks/internal/config"
	"github.com/scubadam/human-tracks/internal/feeds"
	"github.com/scubadam/human-tracks/internal/normalize"
	"github.com/scubadam/human-tracks/internal/providers/musicbrainz"
	"github.com/scubadam/human-tracks/internal/providers/webhook"
	"github.com/scubadam/human-tracks/internal/providers/ytmusic"
	"github.com/scubadam/human-tracks/internal/store"
)

const (
	VerdictAllow = "ALLOW"
	VerdictSkip  = "SKIP"
)

type TrackInput struct {
	Artist     string `json:"artist"`
	Title      string `json:"title,omitempty"`
	Album      string `json:"album,omitempty"`
	Subtitle   string `json:"subtitle,omitempty"`
	ChannelID  string `json:"channel_id,omitempty"`
	Source     string `json:"source,omitempty"`
	DeviceName string `json:"device_name,omitempty"`
	ExtraText  string `json:"extra_text,omitempty"`
}

type VerdictResult struct {
	Artist      string   `json:"artist"`
	Title       string   `json:"title,omitempty"`
	Verdict     string   `json:"verdict"`
	Action      string   `json:"action"`
	MatchedRule string   `json:"matched_rule"`
	Reasons     []string `json:"reasons"`
	Cached      bool     `json:"cached"`
	Mode        string   `json:"mode"`
	CheckedAt   string   `json:"checked_at"`
}

type MusicBrainzLookup interface {
	LookupArtist(ctx context.Context, artist string) (musicbrainz.HumanEvidence, error)
}

type YTMusicLookup interface {
	LookupArtist(ctx context.Context, artist string) (ytmusic.ChannelMetadata, error)
}

type WebhookLookup interface {
	Check(ctx context.Context, req webhook.Request) (webhook.Response, error)
}

type homonymCacheEntry struct {
	isProtected bool
	reason      string
	cachedAt    time.Time
}

type Engine struct {
	store   *store.Store
	feeds   *feeds.Index
	mb      MusicBrainzLookup
	yt      YTMusicLookup
	webhook WebhookLookup
	guard   *SkipGuard

	mu           sync.Mutex
	regexCache   map[string]*regexp.Regexp
	homonymCache map[string]homonymCacheEntry
}

func New(st *store.Store, idx *feeds.Index, mb MusicBrainzLookup, yt YTMusicLookup, wh WebhookLookup) *Engine {
	return &Engine{
		store:        st,
		feeds:        idx,
		mb:           mb,
		yt:           yt,
		webhook:      wh,
		guard:        NewSkipGuard(),
		regexCache:   make(map[string]*regexp.Regexp),
		homonymCache: make(map[string]homonymCacheEntry),
	}
}

func (e *Engine) Guard() *SkipGuard {
	return e.guard
}

func (e *Engine) Check(ctx context.Context, in TrackInput) VerdictResult {
	pol := e.store.Policy()
	lists := e.store.Lists()

	primary, allArtists, inferredTitle := normalize.SplitArtists(in.Artist, in.Title, in.Subtitle)
	if len(allArtists) == 0 && strings.TrimSpace(in.ChannelID) == "" {
		return e.finish(in, primary, inferredTitle, pol, VerdictAllow, "empty_artist", []string{"no artist metadata available"}, false, false)
	}

	artistsToCheck := allArtists
	if pol.CollabPolicy == config.CollabPolicyPrimaryOnly && len(allArtists) > 1 {
		artistsToCheck = []string{allArtists[0]}
	}

	chanKey := normalize.ChannelKey(in.ChannelID)
	primaryKey := normalize.ArtistKey(primary)

	// 1. User Allowlist (highest precedence).
	if matched, reason := e.matchUserLists(artistsToCheck, chanKey, lists.AllowArtists, lists.AllowChannelIDs, lists.AllowPatterns); matched {
		return e.finish(in, primary, inferredTitle, pol, VerdictAllow, "user_allowlist", []string{reason}, false, false)
	}

	// 2. User Blocklist.
	if matched, reason := e.matchUserLists(artistsToCheck, chanKey, lists.BlockArtists, lists.BlockChannelIDs, lists.BlockPatterns); matched {
		return e.finish(in, primary, inferredTitle, pol, VerdictSkip, "user_blocklist", []string{reason}, false, false)
	}

	// 3. Explicit AI disclosure text in track/album/extra metadata.
	if pol.SkipOnAIDisclosure {
		haystack := strings.TrimSpace(in.Title + " " + in.Album + " " + in.ExtraText + " " + in.Subtitle)
		if pat, ok := e.matchRegex(haystack, pol.DisclosurePatterns); ok {
			return e.finish(in, primary, inferredTitle, pol, VerdictSkip, "ai_disclosure_tag", []string{fmt.Sprintf("matched disclosure pattern %q", pat)}, false, false)
		}
	}

	// 4. Community Blocklist Index.
	if e.feeds != nil {
		if chanKey != "" {
			if entry, ok := e.feeds.LookupChannel(chanKey, pol.MinFeedScore); ok {
				return e.finish(in, primary, inferredTitle, pol, VerdictSkip, "community_blocklist_channel",
					[]string{fmt.Sprintf("channel %s listed in %s (score %d)", chanKey, entry.Feed, entry.Score)}, false, false)
			}
		}
		for _, candidate := range artistsToCheck {
			if entry, ok := e.feeds.LookupArtist(candidate, pol.MinFeedScore); ok {
				if pol.ProtectKnownHumanHomonyms && pol.Mode != config.ModeBlocklist && e.mb != nil {
					hKey := fmt.Sprintf("%d|%s", pol.HumanCutoffYear, normalize.ArtistKey(candidate))
					if hc, ok := e.getHomonymCache(hKey); ok {
						if hc.isProtected {
							return e.finish(in, primary, inferredTitle, pol, VerdictAllow, "protected_human_homonym", []string{hc.reason}, true, false)
						}
						return e.finish(in, primary, inferredTitle, pol, VerdictSkip, "community_blocklist_artist",
							[]string{fmt.Sprintf("artist %q listed in %s (score %d)", candidate, entry.Feed, entry.Score)}, true, false)
					}

					mbEv, mbErr := e.mb.LookupArtist(ctx, candidate)
					if mbErr == nil {
						if !mbEv.AITagged && mbEv.Found && mbEv.EarliestYear > 0 && mbEv.EarliestYear < pol.HumanCutoffYear {
							ytBlocked := false
							ytErrOccurred := false
							if e.yt != nil {
								if ytMeta, ytErr := e.yt.LookupArtist(ctx, candidate); ytErr == nil {
									if ytMeta.ChannelID != "" {
										if _, hit := e.feeds.LookupChannel(ytMeta.ChannelID, pol.MinFeedScore); hit {
											ytBlocked = true
										}
									}
									if !ytBlocked && ytMeta.Handle != "" {
										if _, hit := e.feeds.LookupChannel(ytMeta.Handle, pol.MinFeedScore); hit {
											ytBlocked = true
										}
									}
								} else {
									ytErrOccurred = true
								}
							}
							if !ytBlocked {
								reason := fmt.Sprintf("name %q appears in %s, but MusicBrainz shows established artist since %d (< %d)", candidate, entry.Feed, mbEv.EarliestYear, pol.HumanCutoffYear)
								if !ytErrOccurred {
									e.putHomonymCache(hKey, true, reason)
								}
								return e.finish(in, primary, inferredTitle, pol, VerdictAllow, "protected_human_homonym", []string{reason}, false, false)
							}
							e.putHomonymCache(hKey, false, "")
						} else {
							e.putHomonymCache(hKey, false, "")
						}
					}
				}
				return e.finish(in, primary, inferredTitle, pol, VerdictSkip, "community_blocklist_artist",
					[]string{fmt.Sprintf("artist %q listed in %s (score %d)", candidate, entry.Feed, entry.Score)}, false, false)
			}
		}
	}

	// 5. Verdict cache lookup.
	cacheKey := primaryKey
	if chanKey != "" {
		cacheKey = chanKey
	}
	if cacheKey != "" {
		if cv, ok := e.store.GetCached(cacheKey); ok {
			res := VerdictResult{
				Artist:      primary,
				Title:       inferredTitle,
				Verdict:     cv.Verdict,
				Action:      cv.Action,
				MatchedRule: cv.MatchedRule,
				Reasons:     cv.Reasons,
				Cached:      true,
				Mode:        pol.Mode,
				CheckedAt:   time.Now().UTC().Format(time.RFC3339),
			}
			e.recordHistory(in, res, false)
			return res
		}
	}

	// 6. Live external providers (skipped in blocklist_only mode).
	if pol.Mode != config.ModeBlocklist {
		var reasons []string
		providerErrored := false
		var ytMeta ytmusic.ChannelMetadata
		if e.yt != nil && primary != "" {
			if meta, err := e.yt.LookupArtist(ctx, primary); err == nil {
				ytMeta = meta
				if meta.ChannelID != "" && e.feeds != nil {
					if entry, ok := e.feeds.LookupChannel(meta.ChannelID, pol.MinFeedScore); ok {
						return e.finish(in, primary, inferredTitle, pol, VerdictSkip, "community_blocklist_resolved_channel",
							[]string{fmt.Sprintf("resolved YouTube channel %s listed in %s (score %d)", meta.ChannelID, entry.Feed, entry.Score)}, false, true)
					}
				}
				if meta.Handle != "" && e.feeds != nil {
					if entry, ok := e.feeds.LookupChannel(meta.Handle, pol.MinFeedScore); ok {
						return e.finish(in, primary, inferredTitle, pol, VerdictSkip, "community_blocklist_resolved_channel",
							[]string{fmt.Sprintf("resolved YouTube handle %s listed in %s (score %d)", meta.Handle, entry.Feed, entry.Score)}, false, true)
					}
				}
				if pol.SkipOnAIDisclosure && meta.HasAIDisclosure {
					return e.finish(in, primary, inferredTitle, pol, VerdictSkip, "channel_ai_disclosure",
						[]string{"artist channel description discloses generative AI usage"}, false, true)
				}
			} else {
				providerErrored = true
			}
		}

		var mbFound bool
		if e.mb != nil && primary != "" {
			if mbEv, err := e.mb.LookupArtist(ctx, primary); err == nil && mbEv.Found {
				if !mbEv.AITagged && ((mbEv.EarliestYear > 0 && mbEv.EarliestYear < pol.HumanCutoffYear) || mbEv.HasHumanLinks) {
					mbFound = true
					msg := fmt.Sprintf("verified MusicBrainz footprint (%s)", mbEv.MBID)
					if mbEv.EarliestYear > 0 {
						msg = fmt.Sprintf("verified MusicBrainz history since %d (%s)", mbEv.EarliestYear, mbEv.MBID)
					}
					if mbEv.HasHumanLinks {
						msg += " with external human platform links"
					}
					return e.finish(in, primary, inferredTitle, pol, VerdictAllow, "verified_human_footprint", []string{msg}, false, true)
				}
			} else if err != nil {
				providerErrored = true
				reasons = append(reasons, fmt.Sprintf("MusicBrainz lookup unavailable: %v", err))
			}
		}

		// High-confidence synthetic release-farm heuristic.
		if !mbFound && ytMeta.EarliestReleaseYear >= pol.HumanCutoffYear && ytMeta.ReleaseCount >= pol.MaxReleaseVelocityPerYear {
			return e.finish(in, primary, inferredTitle, pol, VerdictSkip, "heuristic_release_farm",
				[]string{fmt.Sprintf("%d releases since %d with no MusicBrainz footprint (threshold %d)", ytMeta.ReleaseCount, ytMeta.EarliestReleaseYear, pol.MaxReleaseVelocityPerYear)}, false, true)
		}

		// Optional user-configured external webhook classifier.
		if e.webhook != nil {
			if whRes, err := e.webhook.Check(ctx, webhook.Request{
				Artist:    primary,
				Title:     inferredTitle,
				Album:     in.Album,
				ChannelID: in.ChannelID,
				Source:    in.Source,
			}); err == nil {
				reason := whRes.Reason
				if reason == "" {
					reason = "external webhook verdict"
				}
				switch whRes.Verdict {
				case "skip":
					return e.finish(in, primary, inferredTitle, pol, VerdictSkip, "webhook_verdict", []string{reason}, false, true)
				case "allow":
					return e.finish(in, primary, inferredTitle, pol, VerdictAllow, "webhook_verdict", []string{reason}, false, true)
				}
			} else {
				providerErrored = true
			}
		}

		if pol.Mode == config.ModeStrict {
			reasons = append(reasons, "strict mode requires verified human footprint or user allowlist")
			return e.finish(in, primary, inferredTitle, pol, VerdictSkip, "strict_unverified_artist", reasons, false, !providerErrored)
		}
		reasons = append(reasons, "no positive AI signals detected (conservative default)")
		return e.finish(in, primary, inferredTitle, pol, VerdictAllow, "conservative_allow_unlisted", reasons, false, !providerErrored)
	}

	return e.finish(in, primary, inferredTitle, pol, VerdictAllow, "conservative_allow_unlisted",
		[]string{"not found in local/community blocklists (blocklist_only mode)"}, false, false)
}

func (e *Engine) finish(in TrackInput, primary, title string, pol config.PolicyConfig, verdict, rule string, reasons []string, cached, storeInCache bool) VerdictResult {
	action := "none"
	if verdict == VerdictSkip {
		action = pol.DefaultAction
	}
	res := VerdictResult{
		Artist:      primary,
		Title:       title,
		Verdict:     verdict,
		Action:      action,
		MatchedRule: rule,
		Reasons:     reasons,
		Cached:      cached,
		Mode:        pol.Mode,
		CheckedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	if storeInCache {
		key := normalize.ChannelKey(in.ChannelID)
		if key == "" {
			key = normalize.ArtistKey(primary)
		}
		if key != "" {
			e.store.PutCached(key, store.CachedVerdict{
				Verdict:     verdict,
				Action:      action,
				MatchedRule: rule,
				Reasons:     reasons,
				ArtistKey:   normalize.ArtistKey(primary),
				ChannelKey:  normalize.ChannelKey(in.ChannelID),
			})
		}
	}
	e.recordHistory(in, res, false)
	return res
}

func (e *Engine) RecordSkipExecuted(in TrackInput, res VerdictResult) {
	e.store.AppendHistory(store.HistoryEntry{
		Timestamp:   time.Now().UTC(),
		Source:      in.Source,
		DeviceName:  in.DeviceName,
		Artist:      res.Artist,
		Title:       res.Title,
		ChannelID:   in.ChannelID,
		Verdict:     res.Verdict,
		Action:      res.Action,
		MatchedRule: res.MatchedRule,
		Reasons:     res.Reasons,
		Skipped:     true,
	})
}

func (e *Engine) recordHistory(in TrackInput, res VerdictResult, skipped bool) {
	e.store.AppendHistory(store.HistoryEntry{
		Timestamp:   time.Now().UTC(),
		Source:      in.Source,
		DeviceName:  in.DeviceName,
		Artist:      res.Artist,
		Title:       res.Title,
		ChannelID:   in.ChannelID,
		Verdict:     res.Verdict,
		Action:      res.Action,
		MatchedRule: res.MatchedRule,
		Reasons:     res.Reasons,
		Skipped:     skipped,
	})
}

func (e *Engine) getHomonymCache(key string) (homonymCacheEntry, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	hc, ok := e.homonymCache[key]
	if !ok || time.Since(hc.cachedAt) > 24*time.Hour {
		if ok {
			delete(e.homonymCache, key)
		}
		return homonymCacheEntry{}, false
	}
	return hc, true
}

func (e *Engine) putHomonymCache(key string, isProtected bool, reason string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.homonymCache) > 2048 {
		e.homonymCache = make(map[string]homonymCacheEntry)
	}
	e.homonymCache[key] = homonymCacheEntry{
		isProtected: isProtected,
		reason:      reason,
		cachedAt:    time.Now(),
	}
}

func (e *Engine) matchUserLists(artists []string, chanKey string, listArtists, listChannels, listPatterns []string) (bool, string) {
	if chanKey != "" {
		for _, ch := range listChannels {
			if normalize.ChannelKey(ch) == chanKey {
				return true, fmt.Sprintf("matched channel ID %s", ch)
			}
		}
	}
	for _, a := range artists {
		ak := normalize.ArtistKey(a)
		for _, item := range listArtists {
			if normalize.ArtistKey(item) == ak {
				return true, fmt.Sprintf("matched artist %q", item)
			}
		}
		if pat, ok := e.matchRegex(a, listPatterns); ok {
			return true, fmt.Sprintf("matched pattern %q", pat)
		}
	}
	return false, ""
}

func (e *Engine) matchRegex(text string, patterns []string) (string, bool) {
	if strings.TrimSpace(text) == "" {
		return "", false
	}
	for _, p := range patterns {
		if strings.TrimSpace(p) == "" {
			continue
		}
		re := e.compiledRegex(p)
		if re == nil {
			continue
		}
		if re.MatchString(text) {
			return p, true
		}
	}
	return "", false
}

func (e *Engine) compiledRegex(pattern string) *regexp.Regexp {
	e.mu.Lock()
	defer e.mu.Unlock()
	if re, ok := e.regexCache[pattern]; ok {
		return re
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil
	}
	if len(e.regexCache) > 512 {
		e.regexCache = make(map[string]*regexp.Regexp)
	}
	e.regexCache[pattern] = re
	return re
}
