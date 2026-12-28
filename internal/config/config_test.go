package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultConfigIsValidAndConservative(t *testing.T) {
	cfg := DefaultConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("DefaultConfig().Validate() error = %v", err)
	}
	if cfg.Policy.Mode != ModeConservative {
		t.Errorf("default mode = %q, want %q", cfg.Policy.Mode, ModeConservative)
	}
	if cfg.Policy.DefaultAction != ActionSkipOnly {
		t.Errorf("default action = %q, want %q", cfg.Policy.DefaultAction, ActionSkipOnly)
	}
	if !cfg.Policy.ProtectKnownHumanHomonyms {
		t.Errorf("ProtectKnownHumanHomonyms should default to true")
	}
	if len(cfg.Feeds) != 3 {
		t.Errorf("expected 3 built-in feeds, got %d", len(cfg.Feeds))
	}
}

func TestLoadFromYAMLAndEnvOverrides(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	yamlContent := `
listen: ":9090"
policy:
  mode: "strict"
  min_feed_score: 9
lists:
  allow_artists:
    - "Human Quartet"
`
	if err := os.WriteFile(path, []byte(yamlContent), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HA_URL", "http://ha.example.local:8123")
	t.Setenv("HA_TOKEN", "test-token")
	t.Setenv("WEBHOOK_VERDICT_URL", "http://webhook.example.local/check")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Listen != ":9090" {
		t.Errorf("Listen = %q, want :9090", cfg.Listen)
	}
	if cfg.Policy.Mode != ModeStrict {
		t.Errorf("Mode = %q, want strict", cfg.Policy.Mode)
	}
	if cfg.Policy.MinFeedScore != 9 {
		t.Errorf("MinFeedScore = %d, want 9", cfg.Policy.MinFeedScore)
	}
	if !cfg.HomeAssistant.Enabled || cfg.HomeAssistant.URL != "http://ha.example.local:8123" {
		t.Errorf("HA env override did not auto-enable HomeAssistant: %+v", cfg.HomeAssistant)
	}
	if !cfg.Providers.Webhook.Enabled || cfg.Providers.Webhook.URL != "http://webhook.example.local/check" {
		t.Errorf("Webhook env override did not auto-enable Webhook: %+v", cfg.Providers.Webhook)
	}
}

func TestValidateRejectsInvalidMode(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Policy.Mode = "bogus"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error for invalid policy mode")
	}
}

func TestOIDCConfigEnvAndValidation(t *testing.T) {
	t.Setenv("OIDC_ISSUER_URL", "https://id.example.test")
	t.Setenv("OIDC_CLIENT_ID", "human-tracks-client")
	t.Setenv("OIDC_CLIENT_SECRET", "test-secret-value")
	t.Setenv("OIDC_REDIRECT_URL", "https://app.example.test/auth/oidc/callback")
	t.Setenv("OIDC_PROVIDER_NAME", "Pocket ID")
	t.Setenv("OIDC_ALLOWED_USERS", "alice, bob@example.test")
	t.Setenv("OIDC_ALLOWED_GROUPS", "admins, listeners")
	t.Setenv("OIDC_SESSION_HOURS", "24")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if !cfg.OIDC.Enabled {
		t.Fatal("expected OIDC auto-enabled via env")
	}
	if cfg.OIDC.ProviderName != "Pocket ID" || cfg.OIDC.SessionHours != 24 {
		t.Fatalf("unexpected OIDC metadata: %+v", cfg.OIDC)
	}
	if len(cfg.OIDC.AllowedUsers) != 2 || cfg.OIDC.AllowedUsers[1] != "bob@example.test" {
		t.Fatalf("unexpected AllowedUsers: %+v", cfg.OIDC.AllowedUsers)
	}
	if len(cfg.OIDC.AllowedGroups) != 2 || cfg.OIDC.AllowedGroups[0] != "admins" {
		t.Fatalf("unexpected AllowedGroups: %+v", cfg.OIDC.AllowedGroups)
	}

	bad := DefaultConfig()
	bad.OIDC.Enabled = true
	bad.OIDC.IssuerURL = "ftp://invalid.example.test"
	bad.OIDC.ClientID = "c1"
	bad.OIDC.RedirectURL = "https://app.example.test/auth/oidc/callback"
	if err := bad.Validate(); err == nil {
		t.Fatal("expected error for non-http OIDC issuer_url")
	}

	bad.OIDC.IssuerURL = "https://id.example.test"
	bad.OIDC.ClientID = ""
	if err := bad.Validate(); err == nil {
		t.Fatal("expected error for empty OIDC client_id")
	}

	bad.OIDC.ClientID = "c1"
	bad.OIDC.RedirectURL = "not-a-url"
	if err := bad.Validate(); err == nil {
		t.Fatal("expected error for invalid OIDC redirect_url")
	}
}
