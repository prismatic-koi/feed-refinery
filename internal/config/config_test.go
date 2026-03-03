package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeTestConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("writing test config: %v", err)
	}
	return path
}

func TestLoad_FullConfig(t *testing.T) {
	yaml := `
server:
  address: ":9090"
anthropic:
  api_key: "test-key-123"
  model: "claude-sonnet-4-20250514"
  max_tokens: 2048
storage:
  path: "./test.db"
defaults:
  poll_interval: "15m"
  retained_items: 100
feeds:
  - name: "Test Feed"
    url: "https://example.com/feed.xml"
    slug: "test-feed"
    poll_interval: "5m"
    retained_items: 25
  - name: "Another Feed"
    url: "https://example.com/feed2.xml"
    slug: "another-feed"
`
	cfg, err := Load(writeTestConfig(t, yaml))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Server
	if cfg.Server.Address != ":9090" {
		t.Errorf("server.address = %q, want %q", cfg.Server.Address, ":9090")
	}

	// Anthropic
	if cfg.Anthropic.APIKey != "test-key-123" {
		t.Errorf("anthropic.api_key = %q, want %q", cfg.Anthropic.APIKey, "test-key-123")
	}
	if cfg.Anthropic.Model != "claude-sonnet-4-20250514" {
		t.Errorf("anthropic.model = %q, want %q", cfg.Anthropic.Model, "claude-sonnet-4-20250514")
	}
	if cfg.Anthropic.MaxTokens != 2048 {
		t.Errorf("anthropic.max_tokens = %d, want %d", cfg.Anthropic.MaxTokens, 2048)
	}

	// Storage
	if cfg.Storage.Path != "./test.db" {
		t.Errorf("storage.path = %q, want %q", cfg.Storage.Path, "./test.db")
	}

	// Defaults
	if cfg.Defaults.PollInterval.Duration != 15*time.Minute {
		t.Errorf("defaults.poll_interval = %v, want %v", cfg.Defaults.PollInterval.Duration, 15*time.Minute)
	}
	if cfg.Defaults.RetainedItems != 100 {
		t.Errorf("defaults.retained_items = %d, want %d", cfg.Defaults.RetainedItems, 100)
	}

	// Feeds
	if len(cfg.Feeds) != 2 {
		t.Fatalf("len(feeds) = %d, want 2", len(cfg.Feeds))
	}

	f0 := cfg.Feeds[0]
	if f0.Name != "Test Feed" {
		t.Errorf("feeds[0].name = %q, want %q", f0.Name, "Test Feed")
	}
	if f0.EffectivePollInterval(cfg.Defaults.PollInterval) != 5*time.Minute {
		t.Errorf("feeds[0] effective poll interval = %v, want %v",
			f0.EffectivePollInterval(cfg.Defaults.PollInterval), 5*time.Minute)
	}
	if f0.EffectiveRetainedItems(cfg.Defaults.RetainedItems) != 25 {
		t.Errorf("feeds[0] effective retained items = %d, want %d",
			f0.EffectiveRetainedItems(cfg.Defaults.RetainedItems), 25)
	}

	// Feed without overrides falls back to defaults.
	f1 := cfg.Feeds[1]
	if f1.EffectivePollInterval(cfg.Defaults.PollInterval) != 15*time.Minute {
		t.Errorf("feeds[1] effective poll interval = %v, want %v",
			f1.EffectivePollInterval(cfg.Defaults.PollInterval), 15*time.Minute)
	}
	if f1.EffectiveRetainedItems(cfg.Defaults.RetainedItems) != 100 {
		t.Errorf("feeds[1] effective retained items = %d, want %d",
			f1.EffectiveRetainedItems(cfg.Defaults.RetainedItems), 100)
	}
}

func TestLoad_Defaults(t *testing.T) {
	yaml := `
anthropic:
  api_key: "test-key"
feeds:
  - name: "Feed"
    url: "https://example.com/feed.xml"
    slug: "feed"
`
	cfg, err := Load(writeTestConfig(t, yaml))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if cfg.Server.Address != ":8080" {
		t.Errorf("default server.address = %q, want %q", cfg.Server.Address, ":8080")
	}
	if cfg.Anthropic.Model != "claude-sonnet-4-20250514" {
		t.Errorf("default anthropic.model = %q, want %q", cfg.Anthropic.Model, "claude-sonnet-4-20250514")
	}
	if cfg.Anthropic.MaxTokens != 1024 {
		t.Errorf("default anthropic.max_tokens = %d, want %d", cfg.Anthropic.MaxTokens, 1024)
	}
	if cfg.Storage.Path != "./data/feed-refinery.db" {
		t.Errorf("default storage.path = %q, want %q", cfg.Storage.Path, "./data/feed-refinery.db")
	}
	if cfg.Defaults.PollInterval.Duration != 30*time.Minute {
		t.Errorf("default poll_interval = %v, want %v", cfg.Defaults.PollInterval.Duration, 30*time.Minute)
	}
	if cfg.Defaults.RetainedItems != 50 {
		t.Errorf("default retained_items = %d, want %d", cfg.Defaults.RetainedItems, 50)
	}
}

func TestLoad_EnvVarSubstitution(t *testing.T) {
	t.Setenv("TEST_API_KEY", "env-key-456")
	t.Setenv("TEST_DB_PATH", "/tmp/test.db")

	yaml := `
anthropic:
  api_key: "${TEST_API_KEY}"
storage:
  path: "${TEST_DB_PATH}"
feeds:
  - name: "Feed"
    url: "https://example.com/feed.xml"
    slug: "feed"
`
	cfg, err := Load(writeTestConfig(t, yaml))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if cfg.Anthropic.APIKey != "env-key-456" {
		t.Errorf("api_key = %q, want %q", cfg.Anthropic.APIKey, "env-key-456")
	}
	if cfg.Storage.Path != "/tmp/test.db" {
		t.Errorf("storage.path = %q, want %q", cfg.Storage.Path, "/tmp/test.db")
	}
}

func TestLoad_EnvVarUnset(t *testing.T) {
	// Ensure the env var is not set.
	t.Setenv("UNSET_VAR_FOR_TEST", "")
	os.Unsetenv("UNSET_VAR_FOR_TEST")

	yaml := `
anthropic:
  api_key: "${UNSET_VAR_FOR_TEST}"
feeds:
  - name: "Feed"
    url: "https://example.com/feed.xml"
    slug: "feed"
`
	// Should fail validation because api_key will be empty.
	_, err := Load(writeTestConfig(t, yaml))
	if err == nil {
		t.Fatal("expected validation error for empty api_key, got nil")
	}
}

func TestLoad_ValidationErrors(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string // substring expected in error
	}{
		{
			name: "missing api_key",
			yaml: `
feeds:
  - name: "Feed"
    url: "https://example.com/feed.xml"
    slug: "feed"
`,
			want: "anthropic.api_key is required",
		},
		{
			name: "no feeds",
			yaml: `
anthropic:
  api_key: "key"
`,
			want: "at least one feed must be configured",
		},
		{
			name: "feed missing name",
			yaml: `
anthropic:
  api_key: "key"
feeds:
  - url: "https://example.com/feed.xml"
    slug: "feed"
`,
			want: "feeds[0].name is required",
		},
		{
			name: "feed missing url",
			yaml: `
anthropic:
  api_key: "key"
feeds:
  - name: "Feed"
    slug: "feed"
`,
			want: "feeds[0].url is required",
		},
		{
			name: "feed missing slug",
			yaml: `
anthropic:
  api_key: "key"
feeds:
  - name: "Feed"
    url: "https://example.com/feed.xml"
`,
			want: "feeds[0].slug is required",
		},
		{
			name: "duplicate slugs",
			yaml: `
anthropic:
  api_key: "key"
feeds:
  - name: "Feed 1"
    url: "https://example.com/feed1.xml"
    slug: "same-slug"
  - name: "Feed 2"
    url: "https://example.com/feed2.xml"
    slug: "same-slug"
`,
			want: "same-slug is duplicated",
		},
		{
			name: "poll interval too short",
			yaml: `
anthropic:
  api_key: "key"
defaults:
  poll_interval: "30s"
feeds:
  - name: "Feed"
    url: "https://example.com/feed.xml"
    slug: "feed"
`,
			want: "poll_interval must be at least 1m",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeTestConfig(t, tt.yaml))
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !contains(err.Error(), tt.want) {
				t.Errorf("error = %q, want substring %q", err.Error(), tt.want)
			}
		})
	}
}

func TestLoad_InvalidYAML(t *testing.T) {
	yaml := `
this is not: valid: yaml: [
`
	_, err := Load(writeTestConfig(t, yaml))
	if err == nil {
		t.Fatal("expected error for invalid YAML, got nil")
	}
}

func TestLoad_FileNotFound(t *testing.T) {
	_, err := Load("/nonexistent/path/config.yaml")
	if err == nil {
		t.Fatal("expected error for missing file, got nil")
	}
}

func TestLoad_InvalidDuration(t *testing.T) {
	yaml := `
anthropic:
  api_key: "key"
defaults:
  poll_interval: "not-a-duration"
feeds:
  - name: "Feed"
    url: "https://example.com/feed.xml"
    slug: "feed"
`
	_, err := Load(writeTestConfig(t, yaml))
	if err == nil {
		t.Fatal("expected error for invalid duration, got nil")
	}
}

func TestDuration_MarshalYAML(t *testing.T) {
	d := Duration{Duration: 15 * time.Minute}
	v, err := d.MarshalYAML()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if v != "15m0s" {
		t.Errorf("marshalled = %q, want %q", v, "15m0s")
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && searchSubstring(s, substr)
}

func searchSubstring(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
