package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config defines Snowball's runtime configuration.
type Config struct {
	Name       string `yaml:"name"`
	MasterName string `yaml:"master_name"`
	MasterID   string `yaml:"master_id"`
	SeedDir    string `yaml:"seed_dir"`
	Timezone   string `yaml:"timezone"`

	Providers []ProviderConfig `yaml:"providers"`
	LLM       LLMOptions       `yaml:"llm"`
	Memory    MemoryConfig     `yaml:"memory"`
	Epoch     EpochConfig      `yaml:"epoch"`
	Jargon    JargonConfig     `yaml:"jargon"`
}

// ProviderConfig describes one ordered OpenAI-compatible LLM provider node in the failover queue.
type ProviderConfig struct {
	Name           string `yaml:"name"`
	BaseURL        string `yaml:"base_url"`
	APIKey         string `yaml:"api_key"`
	Model          string `yaml:"model"`
	NativeVision   bool   `yaml:"native_vision"`
	ThinkingEffort string `yaml:"thinking_effort"`
}

// LLMOptions configures timeouts, retries, and circuit-breaker recovery.
type LLMOptions struct {
	TimeoutSeconds         int     `yaml:"timeout_seconds"`
	CircuitRecoverySeconds int     `yaml:"circuit_recovery_seconds"`
	MaxRetries             int     `yaml:"max_retries"`
	Temperature            float64 `yaml:"temperature"`
	MaxTokens              int     `yaml:"max_tokens"`
	MaxToolSteps           int     `yaml:"max_tool_steps"`
}

// MemoryConfig configures local ONNX embedding and dual-pool diary recall.
type MemoryConfig struct {
	EmbedURL        string `yaml:"embed_url"`
	EmbedTimeoutMs  int    `yaml:"embed_timeout_ms"`
	RecallTopK      int    `yaml:"recall_top_k"`
	ConsolidateHour int    `yaml:"consolidate_hour"` // local hour 0-23; <0 disables
}

// EpochConfig controls KV-cache-friendly frozen history epochs & micro-sliced diary archival.
type EpochConfig struct {
	DiaryTriggerMessages int `yaml:"diary_trigger_messages"` // archive when clean messages in epoch >= N
	KeepAfterArchive     int `yaml:"keep_after_archive"`     // keep latest K clean messages in new epoch
	TimeSplitHours       int `yaml:"time_split_hours"`       // split diary batches across quiet gaps > H hours
}

// JargonConfig controls zero-LLM group jargon hint injection.
type JargonConfig struct {
	Enabled        bool `yaml:"enabled"`
	MaxInject      int  `yaml:"max_inject"`
	MaxInjectChars int  `yaml:"max_inject_chars"`
}

var envVarRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// Default returns sane defaults tailored to Yuki / Snowball.
func Default() *Config {
	return &Config{
		Name:       "Yuki",
		MasterName: "池宇健",
		SeedDir:    "./seed",
		Timezone:   "Asia/Shanghai",
		LLM: LLMOptions{
			TimeoutSeconds:         90,
			CircuitRecoverySeconds: 120,
			MaxRetries:             1,
			Temperature:            0.7,
			MaxTokens:              1024,
			MaxToolSteps:           12,
		},
		Memory: MemoryConfig{
			EmbedURL:        "http://127.0.0.1:18781",
			EmbedTimeoutMs:  1500,
			RecallTopK:      5,
			ConsolidateHour: 3,
		},
		Epoch: EpochConfig{
			DiaryTriggerMessages: 30,
			KeepAfterArchive:     8,
			TimeSplitHours:       4,
		},
		Jargon: JargonConfig{
			Enabled:        true,
			MaxInject:      6,
			MaxInjectChars: 450,
		},
	}
}

// Load reads a YAML file, expands ${ENV_VAR} placeholders, and fills missing defaults.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	expanded := envVarRe.ReplaceAllStringFunc(string(raw), func(m string) string {
		return os.Getenv(m[2 : len(m)-1])
	})

	cfg := Default()
	if err := yaml.Unmarshal([]byte(expanded), cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}

	baseDir := filepath.Dir(path)
	if cfg.SeedDir == "" {
		cfg.SeedDir = filepath.Join(baseDir, "seed")
	} else if !filepath.IsAbs(cfg.SeedDir) {
		cfg.SeedDir = filepath.Join(baseDir, cfg.SeedDir)
	}
	cfg.Normalize()
	return cfg, nil
}

// Normalize enforces safe lower bounds on numeric knobs and fills provider names.
func (c *Config) Normalize() {
	if strings.TrimSpace(c.Name) == "" {
		c.Name = "Yuki"
	}
	if strings.TrimSpace(c.MasterName) == "" {
		c.MasterName = "主人"
	}
	if c.LLM.TimeoutSeconds <= 0 {
		c.LLM.TimeoutSeconds = 90
	}
	if c.LLM.CircuitRecoverySeconds <= 0 {
		c.LLM.CircuitRecoverySeconds = 120
	}
	if c.LLM.MaxTokens <= 0 {
		c.LLM.MaxTokens = 1024
	}
	if c.LLM.MaxToolSteps <= 0 {
		c.LLM.MaxToolSteps = 12
	}
	if c.Memory.EmbedTimeoutMs <= 0 {
		c.Memory.EmbedTimeoutMs = 1500
	}
	if c.Memory.RecallTopK <= 0 {
		c.Memory.RecallTopK = 5
	}
	if c.Epoch.DiaryTriggerMessages <= 0 {
		c.Epoch.DiaryTriggerMessages = 30
	}
	if c.Epoch.KeepAfterArchive <= 0 {
		c.Epoch.KeepAfterArchive = 8
	}
	if c.Epoch.TimeSplitHours <= 0 {
		c.Epoch.TimeSplitHours = 4
	}
	if c.Jargon.MaxInject <= 0 {
		c.Jargon.MaxInject = 6
	}
	if c.Jargon.MaxInjectChars <= 0 {
		c.Jargon.MaxInjectChars = 450
	}
	for i := range c.Providers {
		if strings.TrimSpace(c.Providers[i].Name) == "" {
			c.Providers[i].Name = fmt.Sprintf("provider-%d", i+1)
		}
		c.Providers[i].BaseURL = strings.TrimRight(strings.TrimSpace(c.Providers[i].BaseURL), "/")
	}
}

// Location returns the configured time zone (default UTC+8).
func (c *Config) Location() *time.Location {
	if c.Timezone != "" {
		if loc, err := time.LoadLocation(c.Timezone); err == nil {
			return loc
		}
	}
	return time.FixedZone("CST", 8*3600)
}
