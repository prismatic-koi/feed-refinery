// Package config handles YAML configuration parsing, environment variable
// substitution, and validation for the feed-refinery service.
package config

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the top-level configuration for the feed-refinery service.
type Config struct {
	Server    ServerConfig    `yaml:"server"`
	Anthropic AnthropicConfig `yaml:"anthropic"`
	Storage   StorageConfig   `yaml:"storage"`
	Defaults  DefaultsConfig  `yaml:"defaults"`
	Feeds     []FeedConfig    `yaml:"feeds"`
}

// ServerConfig holds HTTP server settings.
type ServerConfig struct {
	Address string `yaml:"address"`
}

// AnthropicConfig holds Anthropic API client settings.
type AnthropicConfig struct {
	APIKey    string `yaml:"api_key"`
	Model     string `yaml:"model"`
	MaxTokens int    `yaml:"max_tokens"`
}

// StorageConfig holds SQLite database settings.
type StorageConfig struct {
	Path string `yaml:"path"`
}

// DefaultsConfig holds default values applied to all feeds unless overridden.
type DefaultsConfig struct {
	PollInterval  Duration `yaml:"poll_interval"`
	RetainedItems int      `yaml:"retained_items"`
}

// FeedConfig defines a single source feed to monitor.
type FeedConfig struct {
	Name          string   `yaml:"name"`
	URL           string   `yaml:"url"`
	Slug          string   `yaml:"slug"`
	PollInterval  Duration `yaml:"poll_interval,omitempty"`
	RetainedItems *int     `yaml:"retained_items,omitempty"`
	ExcludeTags   []string `yaml:"exclude_tags,omitempty"`
	Dedup         *bool    `yaml:"dedup,omitempty"`
	FetchContent  *bool    `yaml:"fetch_content,omitempty"`
}

// EffectivePollInterval returns the feed's poll interval, falling back to the
// provided default if the feed does not specify its own.
func (f FeedConfig) EffectivePollInterval(def Duration) time.Duration {
	if f.PollInterval.Duration > 0 {
		return f.PollInterval.Duration
	}
	return def.Duration
}

// EffectiveRetainedItems returns the feed's retained item count, falling back
// to the provided default if the feed does not specify its own.
func (f FeedConfig) EffectiveRetainedItems(def int) int {
	if f.RetainedItems != nil {
		return *f.RetainedItems
	}
	return def
}

// EffectiveDedup returns whether deduplication is enabled for this feed.
// Defaults to true if not explicitly set.
func (f FeedConfig) EffectiveDedup() bool {
	if f.Dedup != nil {
		return *f.Dedup
	}
	return true
}

// EffectiveFetchContent returns whether the pipeline should fetch the full
// article text from the link. Defaults to true. Set fetch_content: false for
// feeds (e.g. Medium, Substack) where the RSS description already contains the
// full content and the link returns 403 or adds no value.
func (f FeedConfig) EffectiveFetchContent() bool {
	if f.FetchContent != nil {
		return *f.FetchContent
	}
	return true
}

// Duration is a wrapper around time.Duration that supports YAML unmarshalling
// from human-readable strings like "30m", "1h", "15m".
type Duration struct {
	time.Duration
}

// UnmarshalYAML parses a duration string from YAML.
func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var s string
	if err := value.Decode(&s); err != nil {
		return err
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	d.Duration = parsed
	return nil
}

// MarshalYAML serialises the duration as a human-readable string.
func (d Duration) MarshalYAML() (interface{}, error) {
	return d.Duration.String(), nil
}

// envVarPattern matches ${VAR_NAME} patterns for environment variable substitution.
var envVarPattern = regexp.MustCompile(`\$\{([^}]+)\}`)

// expandEnvVars replaces all ${VAR_NAME} patterns in s with the corresponding
// environment variable values. Unset variables are replaced with empty strings.
func expandEnvVars(s string) string {
	return envVarPattern.ReplaceAllStringFunc(s, func(match string) string {
		varName := envVarPattern.FindStringSubmatch(match)[1]
		return os.Getenv(varName)
	})
}

// Load reads a YAML config file, performs environment variable substitution,
// parses it into a Config struct, and validates the result.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config file: %w", err)
	}

	// Expand environment variables before parsing YAML.
	expanded := expandEnvVars(string(data))

	var cfg Config
	if err := yaml.Unmarshal([]byte(expanded), &cfg); err != nil {
		return nil, fmt.Errorf("parsing config file: %w", err)
	}

	applyDefaults(&cfg)

	if err := validate(&cfg); err != nil {
		return nil, fmt.Errorf("validating config: %w", err)
	}

	return &cfg, nil
}

// applyDefaults sets sensible defaults for any unset configuration values.
func applyDefaults(cfg *Config) {
	if cfg.Server.Address == "" {
		cfg.Server.Address = ":8080"
	}
	if cfg.Anthropic.Model == "" {
		cfg.Anthropic.Model = "claude-haiku-4-5"
	}
	if cfg.Anthropic.MaxTokens == 0 {
		cfg.Anthropic.MaxTokens = 4096
	}
	if cfg.Storage.Path == "" {
		cfg.Storage.Path = "./data/feed-refinery.db"
	}
	if cfg.Defaults.PollInterval.Duration == 0 {
		cfg.Defaults.PollInterval.Duration = 30 * time.Minute
	}
	if cfg.Defaults.RetainedItems == 0 {
		cfg.Defaults.RetainedItems = 50
	}
}

// validate checks that the configuration has all required fields and that
// values are within acceptable ranges.
func validate(cfg *Config) error {
	var errs []string

	if cfg.Anthropic.APIKey == "" {
		errs = append(errs, "anthropic.api_key is required")
	}

	if len(cfg.Feeds) == 0 {
		errs = append(errs, "at least one feed must be configured")
	}

	slugs := make(map[string]bool)
	for i, feed := range cfg.Feeds {
		prefix := fmt.Sprintf("feeds[%d]", i)

		if feed.Name == "" {
			errs = append(errs, prefix+".name is required")
		}
		if feed.URL == "" {
			errs = append(errs, prefix+".url is required")
		}
		if feed.Slug == "" {
			errs = append(errs, prefix+".slug is required")
		} else if slugs[feed.Slug] {
			errs = append(errs, prefix+".slug "+feed.Slug+" is duplicated")
		} else {
			slugs[feed.Slug] = true
		}
	}

	if cfg.Anthropic.MaxTokens < 1 {
		errs = append(errs, "anthropic.max_tokens must be positive")
	}

	if cfg.Defaults.RetainedItems < 1 {
		errs = append(errs, "defaults.retained_items must be positive")
	}

	if cfg.Defaults.PollInterval.Duration < 1*time.Minute {
		errs = append(errs, "defaults.poll_interval must be at least 1m")
	}

	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}

	return nil
}
