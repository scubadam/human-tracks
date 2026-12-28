package config

import (
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	ModeConservative = "conservative"
	ModeStrict       = "strict"
	ModeBlocklist    = "blocklist_only"

	ActionSkipOnly           = "skip_only"
	ActionThumbsDownAndSkip  = "thumbs_down_and_skip"
	CollabPolicyAnyBlocked   = "any_blocked"
	CollabPolicyPrimaryOnly  = "primary_only"
)

type Config struct {
	Listen        string              `yaml:"listen" json:"listen"`
	DataDir       string              `yaml:"data_dir" json:"data_dir"`
	APIToken      string              `yaml:"api_token" json:"api_token,omitempty"`
	OIDC          OIDCConfig          `yaml:"oidc" json:"oidc"`
	Policy        PolicyConfig        `yaml:"policy" json:"policy"`
	Lists         ListsConfig         `yaml:"lists" json:"lists"`
	Feeds         []FeedSource        `yaml:"feeds" json:"feeds"`
	Providers     ProvidersConfig     `yaml:"providers" json:"providers"`
	Cast          CastConfig          `yaml:"cast" json:"cast"`
	HomeAssistant HomeAssistantConfig `yaml:"home_assistant" json:"home_assistant"`
	Privacy       PrivacyConfig       `yaml:"privacy" json:"privacy"`
}

type OIDCConfig struct {
	Enabled       bool     `yaml:"enabled" json:"enabled"`
	IssuerURL     string   `yaml:"issuer_url" json:"issuer_url"`
	ClientID      string   `yaml:"client_id" json:"client_id"`
	ClientSecret  string   `yaml:"client_secret" json:"-"`
	RedirectURL   string   `yaml:"redirect_url" json:"redirect_url"`
	Scopes        []string `yaml:"scopes" json:"scopes"`
	AllowedUsers  []string `yaml:"allowed_users" json:"allowed_users,omitempty"`
	AllowedGroups []string `yaml:"allowed_groups" json:"allowed_groups,omitempty"`
	ProviderName  string   `yaml:"provider_name" json:"provider_name,omitempty"`
	SessionHours  int      `yaml:"session_hours" json:"session_hours"`
}

type PolicyConfig struct {
	Mode                      string   `yaml:"mode" json:"mode"`
	DefaultAction             string   `yaml:"default_action" json:"default_action"`
	MinFeedScore              int      `yaml:"min_feed_score" json:"min_feed_score"`
	ProtectKnownHumanHomonyms bool     `yaml:"protect_known_human_homonyms" json:"protect_known_human_homonyms"`
	SkipOnAIDisclosure        bool     `yaml:"skip_on_ai_disclosure" json:"skip_on_ai_disclosure"`
	CollabPolicy              string   `yaml:"collab_policy" json:"collab_policy"`
	DisclosurePatterns        []string `yaml:"disclosure_patterns" json:"disclosure_patterns"`
	MaxReleaseVelocityPerYear int      `yaml:"max_release_velocity_per_year" json:"max_release_velocity_per_year"`
	HumanCutoffYear           int      `yaml:"human_cutoff_year" json:"human_cutoff_year"`
	SkipDedupSeconds          int      `yaml:"skip_dedup_seconds" json:"skip_dedup_seconds"`
	MaxConsecutiveSkips       int      `yaml:"max_consecutive_skips" json:"max_consecutive_skips"`
	CooldownSeconds           int      `yaml:"cooldown_seconds" json:"cooldown_seconds"`
}

type ListsConfig struct {
	AllowArtists    []string `yaml:"allow_artists" json:"allow_artists"`
	AllowChannelIDs []string `yaml:"allow_channel_ids" json:"allow_channel_ids"`
	AllowPatterns   []string `yaml:"allow_patterns" json:"allow_patterns"`
	BlockArtists    []string `yaml:"block_artists" json:"block_artists"`
	BlockChannelIDs []string `yaml:"block_channel_ids" json:"block_channel_ids"`
	BlockPatterns   []string `yaml:"block_patterns" json:"block_patterns"`
}

type FeedSource struct {
	Name              string `yaml:"name" json:"name"`
	URL               string `yaml:"url" json:"url"`
	Format            string `yaml:"format" json:"format"`
	Enabled           bool   `yaml:"enabled" json:"enabled"`
	SyncIntervalHours int    `yaml:"sync_interval_hours" json:"sync_interval_hours"`
}

type ProvidersConfig struct {
	MusicBrainz ProviderEndpoint `yaml:"musicbrainz" json:"musicbrainz"`
	YTMusic     ProviderEndpoint `yaml:"ytmusic" json:"ytmusic"`
	Webhook     WebhookProvider  `yaml:"webhook" json:"webhook"`
}

type ProviderEndpoint struct {
	Enabled   bool   `yaml:"enabled" json:"enabled"`
	BaseURL   string `yaml:"base_url" json:"base_url"`
	TimeoutMs int    `yaml:"timeout_ms" json:"timeout_ms"`
}

type WebhookProvider struct {
	Enabled   bool   `yaml:"enabled" json:"enabled"`
	URL       string `yaml:"url" json:"url"`
	TimeoutMs int    `yaml:"timeout_ms" json:"timeout_ms"`
}

type CastConfig struct {
	Enabled             bool     `yaml:"enabled" json:"enabled"`
	MDNSEnabled         bool     `yaml:"mdns_enabled" json:"mdns_enabled"`
	StaticDevices       []string `yaml:"static_devices" json:"static_devices"`
	IncludeDevices      []string `yaml:"include_devices" json:"include_devices"`
	ExcludeDevices      []string `yaml:"exclude_devices" json:"exclude_devices"`
	OnlyApps            []string `yaml:"only_apps" json:"only_apps"`
	PollIntervalSeconds int      `yaml:"poll_interval_seconds" json:"poll_interval_seconds"`
}

type HomeAssistantConfig struct {
	Enabled     bool     `yaml:"enabled" json:"enabled"`
	URL         string   `yaml:"url" json:"url"`
	Token       string   `yaml:"token" json:"token,omitempty"`
	EntityGlobs []string `yaml:"entity_globs" json:"entity_globs"`
	OnlyApps    []string `yaml:"only_apps" json:"only_apps"`
}

type PrivacyConfig struct {
	KeepHistory       bool `yaml:"keep_history" json:"keep_history"`
	MaxHistoryEntries int  `yaml:"max_history_entries" json:"max_history_entries"`
	CacheTTLHours     int  `yaml:"cache_ttl_hours" json:"cache_ttl_hours"`
}

// DefaultConfig returns safe conservative defaults requiring zero secrets.
func DefaultConfig() Config {
	return Config{
		Listen:  "127.0.0.1:8080",
		DataDir: "./data",
		OIDC: OIDCConfig{
			Enabled:       false,
			Scopes:        []string{"openid", "profile", "email"},
			AllowedUsers:  []string{},
			AllowedGroups: []string{},
			ProviderName:  "SSO",
			SessionHours:  168,
		},
		Policy: PolicyConfig{
			Mode:                      ModeConservative,
			DefaultAction:             ActionSkipOnly,
			MinFeedScore:              6,
			ProtectKnownHumanHomonyms: true,
			SkipOnAIDisclosure:        true,
			CollabPolicy:              CollabPolicyAnyBlocked,
			DisclosurePatterns: []string{
				`(?i)\b(fully gen ai|ai[- ]generated|made with suno|made with udio|suno ai|udio ai)\b`,
			},
			MaxReleaseVelocityPerYear: 15,
			HumanCutoffYear:           2023,
			SkipDedupSeconds:          15,
			MaxConsecutiveSkips:       5,
			CooldownSeconds:           60,
		},
		Lists: ListsConfig{
			AllowArtists:    []string{},
			AllowChannelIDs: []string{},
			AllowPatterns:   []string{},
			BlockArtists:    []string{},
			BlockChannelIDs: []string{},
			BlockPatterns:   []string{},
		},
		Feeds: []FeedSource{
			{
				Name:              "mankidev-aimusic",
				URL:               "https://raw.githubusercontent.com/mankidev/aimusic-blocklist/HEAD/data/blocklist.json",
				Format:            "mankidev_json",
				Enabled:           true,
				SyncIntervalHours: 24,
			},
			{
				Name:              "soul-over-ai",
				URL:               "https://raw.githubusercontent.com/xoundbyte/soul-over-ai/HEAD/dist/artists.json",
				Format:            "soul_over_ai_json",
				Enabled:           true,
				SyncIntervalHours: 24,
			},
			{
				Name:              "aislist",
				URL:               "https://raw.githubusercontent.com/Override92/AiSList/HEAD/AiSList/aislist_blocklist.txt",
				Format:            "aislist_txt",
				Enabled:           true,
				SyncIntervalHours: 24,
			},
		},
		Providers: ProvidersConfig{
			MusicBrainz: ProviderEndpoint{
				Enabled:   true,
				BaseURL:   "https://musicbrainz.org",
				TimeoutMs: 2500,
			},
			YTMusic: ProviderEndpoint{
				Enabled:   true,
				BaseURL:   "https://music.youtube.com",
				TimeoutMs: 2500,
			},
			Webhook: WebhookProvider{
				Enabled:   false,
				TimeoutMs: 2000,
			},
		},
		Cast: CastConfig{
			Enabled:             true,
			MDNSEnabled:         true,
			StaticDevices:       []string{},
			IncludeDevices:      []string{},
			ExcludeDevices:      []string{},
			OnlyApps:            []string{"YouTube Music", "YouTube"},
			PollIntervalSeconds: 15,
		},
		HomeAssistant: HomeAssistantConfig{
			Enabled:     false,
			EntityGlobs: []string{"media_player.*"},
			OnlyApps:    []string{"YouTube Music", "Music Assistant", ""},
		},
		Privacy: PrivacyConfig{
			KeepHistory:       true,
			MaxHistoryEntries: 500,
			CacheTTLHours:     168,
		},
	}
}

// Load reads configuration from optional YAML file path and applies env overrides.
func Load(path string) (Config, error) {
	cfg := DefaultConfig()
	if strings.TrimSpace(path) != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return cfg, fmt.Errorf("read config %q: %w", path, err)
		}
		if err := yaml.Unmarshal(raw, &cfg); err != nil {
			return cfg, fmt.Errorf("parse config %q: %w", path, err)
		}
	}
	applyEnv(&cfg)
	if len(cfg.OIDC.Scopes) == 0 {
		cfg.OIDC.Scopes = []string{"openid", "profile", "email"}
	}
	if strings.TrimSpace(cfg.OIDC.ProviderName) == "" {
		cfg.OIDC.ProviderName = "SSO"
	}
	if cfg.OIDC.SessionHours == 0 {
		cfg.OIDC.SessionHours = 168
	}
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func applyEnv(cfg *Config) {
	if v := strings.TrimSpace(os.Getenv("HUMAN_TRACKS_LISTEN")); v != "" {
		cfg.Listen = v
	}
	if v := strings.TrimSpace(os.Getenv("HUMAN_TRACKS_DATA_DIR")); v != "" {
		cfg.DataDir = v
	}
	if v := strings.TrimSpace(os.Getenv("HUMAN_TRACKS_API_TOKEN")); v != "" {
		cfg.APIToken = v
	}
	if v := strings.TrimSpace(os.Getenv("HA_URL")); v != "" {
		cfg.HomeAssistant.URL = v
	}
	if v := strings.TrimSpace(os.Getenv("HA_TOKEN")); v != "" {
		cfg.HomeAssistant.Token = v
	}
	if cfg.HomeAssistant.URL != "" && cfg.HomeAssistant.Token != "" {
		cfg.HomeAssistant.Enabled = true
	}
	if v := strings.TrimSpace(os.Getenv("WEBHOOK_VERDICT_URL")); v != "" {
		cfg.Providers.Webhook.URL = v
		cfg.Providers.Webhook.Enabled = true
	}
	if v := strings.TrimSpace(os.Getenv("OIDC_ISSUER_URL")); v != "" {
		cfg.OIDC.IssuerURL = v
	}
	if v := strings.TrimSpace(os.Getenv("OIDC_CLIENT_ID")); v != "" {
		cfg.OIDC.ClientID = v
	}
	if v := strings.TrimSpace(os.Getenv("OIDC_CLIENT_SECRET")); v != "" {
		cfg.OIDC.ClientSecret = v
	}
	if v := strings.TrimSpace(os.Getenv("OIDC_REDIRECT_URL")); v != "" {
		cfg.OIDC.RedirectURL = v
	}
	if v := strings.TrimSpace(os.Getenv("OIDC_PROVIDER_NAME")); v != "" {
		cfg.OIDC.ProviderName = v
	}
	if v := strings.TrimSpace(os.Getenv("OIDC_ALLOWED_USERS")); v != "" {
		cfg.OIDC.AllowedUsers = splitCSV(v)
	}
	if v := strings.TrimSpace(os.Getenv("OIDC_ALLOWED_GROUPS")); v != "" {
		cfg.OIDC.AllowedGroups = splitCSV(v)
	}
	if v := strings.TrimSpace(os.Getenv("OIDC_SESSION_HOURS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.OIDC.SessionHours = n
		}
	}
	if strings.TrimSpace(cfg.OIDC.IssuerURL) != "" && strings.TrimSpace(cfg.OIDC.ClientID) != "" {
		cfg.OIDC.Enabled = true
	}
}

func splitCSV(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (c Config) Validate() error {
	if err := c.OIDC.Validate(); err != nil {
		return err
	}
	if err := c.Policy.Validate(); err != nil {
		return err
	}
	if c.Privacy.MaxHistoryEntries < 0 {
		return fmt.Errorf("privacy.max_history_entries must be >= 0")
	}
	if c.Privacy.CacheTTLHours < 1 {
		return fmt.Errorf("privacy.cache_ttl_hours must be >= 1")
	}
	return nil
}

func (o OIDCConfig) Validate() error {
	if !o.Enabled {
		return nil
	}
	if err := validateHTTPURL("oidc.issuer_url", o.IssuerURL); err != nil {
		return err
	}
	if strings.TrimSpace(o.ClientID) == "" {
		return fmt.Errorf("oidc.client_id must not be empty when oidc.enabled is true")
	}
	if err := validateHTTPURL("oidc.redirect_url", o.RedirectURL); err != nil {
		return err
	}
	if o.SessionHours < 1 {
		return fmt.Errorf("oidc.session_hours must be >= 1")
	}
	return nil
}

func validateHTTPURL(field, raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s must be a valid http(s) URL", field)
	}
	return nil
}

func (p PolicyConfig) Validate() error {
	switch p.Mode {
	case ModeConservative, ModeStrict, ModeBlocklist:
	default:
		return fmt.Errorf("invalid policy.mode %q (want conservative, strict, or blocklist_only)", p.Mode)
	}
	switch p.DefaultAction {
	case ActionSkipOnly, ActionThumbsDownAndSkip:
	default:
		return fmt.Errorf("invalid policy.default_action %q (want skip_only or thumbs_down_and_skip)", p.DefaultAction)
	}
	switch p.CollabPolicy {
	case CollabPolicyAnyBlocked, CollabPolicyPrimaryOnly:
	default:
		return fmt.Errorf("invalid policy.collab_policy %q (want any_blocked or primary_only)", p.CollabPolicy)
	}
	if p.SkipDedupSeconds < 1 {
		return fmt.Errorf("policy.skip_dedup_seconds must be >= 1")
	}
	if p.MaxConsecutiveSkips < 1 {
		return fmt.Errorf("policy.max_consecutive_skips must be >= 1")
	}
	if p.CooldownSeconds < 1 {
		return fmt.Errorf("policy.cooldown_seconds must be >= 1")
	}
	if p.HumanCutoffYear < 1900 || p.HumanCutoffYear > 2100 {
		return fmt.Errorf("policy.human_cutoff_year out of range: %d", p.HumanCutoffYear)
	}
	for _, pat := range p.DisclosurePatterns {
		if strings.TrimSpace(pat) == "" {
			continue
		}
		if _, err := regexp.Compile(pat); err != nil {
			return fmt.Errorf("invalid policy.disclosure_patterns entry %q: %w", pat, err)
		}
	}
	return nil
}
