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
	Name            string   `yaml:"name"`
	Aliases         []string `yaml:"aliases"` // nicknames that count as addressing Yuki (e.g. yuki, 小雪, 雪球)
	MasterName      string   `yaml:"master_name"`
	MasterID        string   `yaml:"master_id"`
	SeedDir         string   `yaml:"seed_dir"`
	Timezone        string   `yaml:"timezone"`
	CameraBridgeURL string   `yaml:"camera_bridge_url"` // optional host camera+screen bridge (e.g. http://127.0.0.1:8779)

	Providers []ProviderConfig  `yaml:"providers"`
	LLM       LLMOptions        `yaml:"llm"`
	Memory    MemoryConfig      `yaml:"memory"`
	Epoch     EpochConfig       `yaml:"epoch"`
	Rhythm    RhythmConfig      `yaml:"rhythm"`
	Jargon    JargonConfig      `yaml:"jargon"`
	Maid      MaidConfig        `yaml:"maid"`
	Art       ArtConfig         `yaml:"art"`
	Web       WebConfig         `yaml:"web"`
	Inbound   InboundConfig     `yaml:"inbound"`
	MCP       []MCPServerConfig `yaml:"mcp"`
	NapCat    NapCatConfig      `yaml:"napcat"`
}

// InboundConfig configures Snowball's unified inbound event subscription bus (local HTTP webhook + periodic schedules).
type InboundConfig struct {
	WebhookAddr   string               `yaml:"webhook_addr"`  // loopback listen address (e.g. "127.0.0.1:18782"); empty disables HTTP endpoint
	WebhookToken  string               `yaml:"webhook_token"` // optional Bearer / X-Snowball-Token auth
	PosterDir     string               `yaml:"poster_dir"`    // output directory for rendered daily posters (default ./workspace/posters)
	Subscriptions []SubscriptionConfig `yaml:"subscriptions"` // periodic cron-like subscriptions
}

// SubscriptionConfig defines one declarative periodic inbound trigger.
type SubscriptionConfig struct {
	ID            string   `yaml:"id"`
	Enabled       bool     `yaml:"enabled"`
	Kind          string   `yaml:"kind"`           // "daily_diary_poster" | "prompt"
	Schedule      string   `yaml:"schedule"`       // daily local time "HH:MM" (e.g. "23:30")
	Weekdays      []string `yaml:"weekdays"`       // optional weekday filter (e.g. ["mon","wed","fri","sun"]); empty = every day
	Target        string   `yaml:"target"`         // "active_groups" | "qq:group:<gid>" | "qq:private:<uid>"
	RequireActive bool     `yaml:"require_active"` // if true, dormant QQ groups are skipped with 0 LLM cost
	PreloadGroups []string `yaml:"preload_groups"` // deferred tool groups pre-loaded for this turn (e.g. ["art", "poster"])
	Prompt        string   `yaml:"prompt"`         // prompt body for kind="prompt" (or extra instruction for built-in kinds)
	MinMessages   int      `yaml:"min_messages"`   // optional minimum daily messages for daily_diary_poster (default 3)
}

// WebConfig configures real-time web search (Tavily / SearXNG / DuckDuckGo fallback) and web_fetch.
type WebConfig struct {
	TavilyAPIKey   string `yaml:"tavily_api_key"`
	SearchEndpoint string `yaml:"search_endpoint"` // optional SearXNG JSON endpoint
	ProxyURL       string `yaml:"proxy_url"`       // optional HTTP/SOCKS5 proxy URL for web_search/web_fetch
	TimeoutSeconds int    `yaml:"timeout_seconds"` // default 20
}

// ArtConfig configures native Go image generation, character reference assets, and /抽图 prompt gacha.
type ArtConfig struct {
	Enabled        bool     `yaml:"enabled"`
	BaseURL        string   `yaml:"base_url"` // OpenAI-compatible Images endpoint (e.g. https://magpieimage.sualoom.com/v1)
	APIKey         string   `yaml:"api_key"`
	Model          string   `yaml:"model"`            // e.g. gptfree-pool/gpt-image-2.6-sunburst
	TimeoutSeconds int      `yaml:"timeout_seconds"`  // default 150
	OutputDir      string   `yaml:"output_dir"`       // default ./workspace/generated
	ZakoDir        string   `yaml:"zako_dir"`         // optional read-only path to zako prompts.db + tag_map.sqlite
	GachaRatings   []string `yaml:"gacha_ratings"`    // default ["G", "S", "Q"] (never E)
	ZakoShare      float64  `yaml:"zako_share"`       // default 0.90
	Protocol       string   `yaml:"protocol"`         // auto, openai, dashscope
	MaxConcurrent  int      `yaml:"max_concurrent"`   // default 2
	MaxQueued      int      `yaml:"max_queued"`       // default 16
	MaxReferences  int      `yaml:"max_references"`   // default 16 for Magpie, 4 elsewhere
	EditImageField string   `yaml:"edit_image_field"` // auto, image, image[]
}

// MaidConfig configures Snowball's integrated Maid ("Mio") background task executor.
type MaidConfig struct {
	Enabled            *bool            `yaml:"enabled"`               // nil = auto (true unless default_backend == "off" or max_concurrent == 0)
	Name               string           `yaml:"name"`                  // maid display name (default "Mio")
	MaxConcurrent      int              `yaml:"max_concurrent"`        // concurrent task slots (default 3)
	ProviderName       string           `yaml:"provider_name"`         // optional name referencing a node in top-level providers (e.g. "deepseek")
	Providers          []ProviderConfig `yaml:"providers"`             // optional dedicated LLM failover queue for Mio
	Temperature        *float64         `yaml:"temperature"`           // default 0.3 for crisp engineering precision
	MaxTokens          int              `yaml:"max_tokens"`            // default 4096 (code/file writes need >1024)
	WorkspaceDir       string           `yaml:"workspace_dir"`         // default ./workspace/maid
	SharedUserMemory   string           `yaml:"shared_user_memory"`    // read-only host USER.md path (e.g. /home/asumi/.dsh/memory/USER.md)
	TimeoutSeconds     int              `yaml:"timeout_seconds"`       // active compute budget per task (default 900)
	AskTimeoutSeconds  int              `yaml:"ask_timeout_seconds"`   // max wait when Mio pauses to ask Yuki (default 1800)
	MaxSteps           int              `yaml:"max_steps"`             // max ReAct tool steps per task (default 40)
	MaxToolOutputRunes int              `yaml:"max_tool_output_runes"` // single tool inline cap before spill-to-disk (default 10000)
	SoftContextRunes   int              `yaml:"soft_context_runes"`    // trigger one-shot Epoch pruning to keep KV cache warm (default 64000)
	HardContextRunes   int              `yaml:"hard_context_runes"`    // absolute pre-flight hard ceiling against runaway bills (default 100000)
	MaxVisionImages    int              `yaml:"max_vision_images"`     // max inline images kept in Mio context (default 2)

	// Legacy compatibility fields (kept so older config.yaml files still load cleanly).
	DefaultBackend string `yaml:"default_backend"` // "native" | "subagent" | "dsh" | "off"
	DSHBin         string `yaml:"dsh_bin"`
	DSHProfile     string `yaml:"dsh_profile"`
}

// IsEnabled reports whether the Maid executor should start.
func (m MaidConfig) IsEnabled() bool {
	if m.Enabled != nil {
		return *m.Enabled
	}
	if strings.EqualFold(strings.TrimSpace(m.DefaultBackend), "off") {
		return false
	}
	return m.MaxConcurrent != 0
}

// MCPServerConfig describes one external MCP sidecar (browser / phone / art_gacha / etc.).
type MCPServerConfig struct {
	Name    string            `yaml:"name"`
	Summary string            `yaml:"summary"` // 1-line summary shown in Layer 0 when deferred
	Command string            `yaml:"command"` // stdio transport command
	Args    []string          `yaml:"args"`
	Env     map[string]string `yaml:"env"`
	URL     string            `yaml:"url"` // optional HTTP JSON-RPC endpoint
	Headers map[string]string `yaml:"headers"`
	Allow   []string          `yaml:"allow"`
	Deny    []string          `yaml:"deny"`
	Eager   bool              `yaml:"eager"` // false (default): lazy deferred group via load_tools
}

// ProviderConfig describes one ordered OpenAI-compatible LLM provider node in the failover queue.
type ProviderConfig struct {
	Name           string `yaml:"name"`
	BaseURL        string `yaml:"base_url"`
	APIKey         string `yaml:"api_key"`
	Model          string `yaml:"model"`
	NativeVision   bool   `yaml:"native_vision"`
	ThinkingEffort string `yaml:"thinking_effort"`
	API            string `yaml:"api"` // "" | "chat" = /chat/completions, "responses" = /responses
}

// UsesResponsesAPI reports whether this provider speaks the OpenAI /v1/responses protocol
// instead of /chat/completions (needed by models that reject function tools on chat completions).
func (p ProviderConfig) UsesResponsesAPI() bool {
	return strings.EqualFold(strings.TrimSpace(p.API), "responses")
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
	DiaryTriggerMessages    int `yaml:"diary_trigger_messages"`     // archive when unarchived messages >= N (and cooldown met)
	HardTriggerMessages     int `yaml:"hard_trigger_messages"`      // archive immediately once unarchived messages >= M (caps context length)
	MinDiaryIntervalMinutes int `yaml:"min_diary_interval_minutes"` // min cooldown between automatic diary writes
	KeepAfterArchive        int `yaml:"keep_after_archive"`         // keep latest K clean messages in new epoch
	TimeSplitHours          int `yaml:"time_split_hours"`           // split diary batches across quiet gaps > H hours
}

// RhythmConfig blends Yuki's organic energy/hormone model with Albedo's anti-spam attention guard.
type RhythmConfig struct {
	GroupDebounceMs          int     `yaml:"group_debounce_ms"`
	GroupAddressedDebounceMs int     `yaml:"group_addressed_debounce_ms"`
	PrivateDebounceMs        int     `yaml:"private_debounce_ms"`
	MaxEnergy                float64 `yaml:"max_energy"`
	InitialEnergy            float64 `yaml:"initial_energy"`
	MinActiveEnergy          float64 `yaml:"min_active_energy"`
	ReplyEnergyCost          float64 `yaml:"reply_energy_cost"`
	EnergyRecoverPerMin      float64 `yaml:"energy_recover_per_min"`
	ReplyThreshold           float64 `yaml:"reply_threshold"`
	ActivitySensitivity      float64 `yaml:"activity_sensitivity"`
	ActivityDecay            float64 `yaml:"activity_decay"`
	SigmoidCentre            float64 `yaml:"sigmoid_centre"`
	SigmoidAlpha             float64 `yaml:"sigmoid_alpha"`
	ActiveWindowSeconds      int     `yaml:"active_window_seconds"`
	PartnerWindowSeconds     int     `yaml:"partner_window_seconds"`
	MaxPartnerFollowUps      int     `yaml:"max_partner_follow_ups"`
	MaxUnaddressedReplies    int     `yaml:"max_unaddressed_replies"`
	MaxBotChain              int     `yaml:"max_bot_chain"`
	BotChainCooldownSec      int     `yaml:"bot_chain_cooldown_seconds"`
	HushMinutes              int     `yaml:"hush_minutes"`
	ProactivePerHour         int     `yaml:"proactive_per_hour"`
	ProactiveMinGapSeconds   int     `yaml:"proactive_min_gap_seconds"`
}

// JargonConfig controls zero-LLM group jargon hint injection and optional background mining.
type JargonConfig struct {
	Enabled        bool `yaml:"enabled"`
	MiningEnabled  bool `yaml:"mining_enabled"`
	MaxInject      int  `yaml:"max_inject"`
	MaxInjectChars int  `yaml:"max_inject_chars"`
}

// NapCatConfig configures the OneBot v11 / NapCat WebSocket adapter.
type NapCatConfig struct {
	Enabled         bool     `yaml:"enabled"`
	WSURL           string   `yaml:"ws_url"`
	AccessToken     string   `yaml:"access_token"`
	SelfID          string   `yaml:"self_id"`
	MasterIDs       []string `yaml:"master_ids"`
	KnownBotIDs     []string `yaml:"known_bot_ids"`
	BotWhitelist    []string `yaml:"bot_whitelist"` // friendly BOT QQ IDs allowed to interact under anti-loop guardrails (original Yuki target.whitelist)
	TargetGroups    []string `yaml:"target_groups"`
	AllowAllPrivate bool     `yaml:"allow_all_private"`
	BubbleGapMs     int      `yaml:"bubble_gap_ms"`
	LongTextMode    string   `yaml:"long_text_mode"` // "card_and_forward" (default) | "forward_only" | "off"
	CardPython      string   `yaml:"card_python"`    // optional python binary with playwright for Yuki note card rendering
}

var envVarRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// Default returns sane defaults tailored to Yuki / Snowball.
func Default() *Config {
	return &Config{
		Name:            "Yuki",
		Aliases:         []string{"yuki", "雪球", "小雪"},
		MasterName:      "池宇健",
		MasterID:        "737337230",
		SeedDir:         "./seed",
		Timezone:        "Asia/Shanghai",
		CameraBridgeURL: "http://127.0.0.1:8779",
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
			DiaryTriggerMessages:    60,
			HardTriggerMessages:     120,
			MinDiaryIntervalMinutes: 30,
			KeepAfterArchive:        10,
			TimeSplitHours:          4,
		},
		Rhythm: RhythmConfig{
			GroupDebounceMs:          30000,
			GroupAddressedDebounceMs: 1800,
			PrivateDebounceMs:        1500,
			MaxEnergy:                90,
			InitialEnergy:            50,
			MinActiveEnergy:          25,
			ReplyEnergyCost:          6,
			EnergyRecoverPerMin:      0.5,
			ReplyThreshold:           50,
			ActivitySensitivity:      0.10,
			ActivityDecay:            0.70,
			SigmoidCentre:            50.0,
			SigmoidAlpha:             0.08,
			ActiveWindowSeconds:      45,
			PartnerWindowSeconds:     90,
			MaxPartnerFollowUps:      3,
			MaxUnaddressedReplies:    1,
			MaxBotChain:              2,
			BotChainCooldownSec:      600,
			HushMinutes:              120,
			ProactivePerHour:         6,
			ProactiveMinGapSeconds:   180,
		},
		Jargon: JargonConfig{
			Enabled:        true,
			MiningEnabled:  true,
			MaxInject:      6,
			MaxInjectChars: 450,
		},
		Maid: MaidConfig{
			Name:               "Mio",
			MaxConcurrent:      3,
			MaxTokens:          4096,
			TimeoutSeconds:     900,
			AskTimeoutSeconds:  1800,
			MaxSteps:           40,
			MaxToolOutputRunes: 10000,
			SoftContextRunes:   64000,
			HardContextRunes:   100000,
			MaxVisionImages:    2,
			DefaultBackend:     "native",
		},
		Art: ArtConfig{
			Enabled:        false,
			TimeoutSeconds: 150,
			GachaRatings:   []string{"G", "S", "Q"},
			ZakoShare:      0.90,
		},
		Web: WebConfig{
			TimeoutSeconds: 20,
		},
		Inbound: InboundConfig{
			WebhookAddr: "127.0.0.1:18782",
			PosterDir:   "./workspace/posters",
		},
		NapCat: NapCatConfig{
			Enabled:         false,
			WSURL:           "ws://127.0.0.1:3001",
			SelfID:          "3580583831",
			MasterIDs:       []string{"737337230"},
			AllowAllPrivate: true,
			BubbleGapMs:     550,
			LongTextMode:    "card_and_forward",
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
		c.Epoch.DiaryTriggerMessages = 60
	}
	if c.Epoch.HardTriggerMessages <= 0 {
		c.Epoch.HardTriggerMessages = c.Epoch.DiaryTriggerMessages * 2
	}
	if c.Epoch.MinDiaryIntervalMinutes < 0 {
		c.Epoch.MinDiaryIntervalMinutes = 0
	}
	if c.Epoch.KeepAfterArchive <= 0 {
		c.Epoch.KeepAfterArchive = 10
	}
	if c.Epoch.TimeSplitHours <= 0 {
		c.Epoch.TimeSplitHours = 4
	}
	if c.Rhythm.GroupAddressedDebounceMs <= 0 {
		c.Rhythm.GroupAddressedDebounceMs = 1800
	}
	if c.Rhythm.MaxEnergy <= 0 {
		c.Rhythm.MaxEnergy = 90
	}
	if c.Rhythm.InitialEnergy <= 0 {
		c.Rhythm.InitialEnergy = 50
	}
	if c.Rhythm.MinActiveEnergy <= 0 {
		c.Rhythm.MinActiveEnergy = 25
	}
	if c.Rhythm.ReplyEnergyCost <= 0 {
		c.Rhythm.ReplyEnergyCost = 6
	}
	if c.Rhythm.EnergyRecoverPerMin <= 0 {
		c.Rhythm.EnergyRecoverPerMin = 0.5
	}
	if c.Rhythm.ReplyThreshold <= 0 {
		c.Rhythm.ReplyThreshold = 50
	}
	if c.Rhythm.ActivitySensitivity <= 0 || c.Rhythm.ActivitySensitivity > 1 {
		c.Rhythm.ActivitySensitivity = 0.10
	}
	if c.Rhythm.ActivityDecay <= 0 || c.Rhythm.ActivityDecay >= 1 {
		c.Rhythm.ActivityDecay = 0.70
	}
	if c.Rhythm.SigmoidCentre <= 0 {
		c.Rhythm.SigmoidCentre = 50.0
	}
	if c.Rhythm.SigmoidAlpha <= 0 {
		c.Rhythm.SigmoidAlpha = 0.08
	}
	if c.Rhythm.ActiveWindowSeconds <= 0 {
		c.Rhythm.ActiveWindowSeconds = 45
	}
	if c.Rhythm.PartnerWindowSeconds <= 0 {
		c.Rhythm.PartnerWindowSeconds = 90
	}
	if c.Rhythm.MaxPartnerFollowUps <= 0 {
		c.Rhythm.MaxPartnerFollowUps = 3
	}
	if c.Rhythm.MaxUnaddressedReplies <= 0 {
		c.Rhythm.MaxUnaddressedReplies = 1
	}
	if c.Rhythm.MaxBotChain <= 0 {
		c.Rhythm.MaxBotChain = 2
	}
	if c.Rhythm.BotChainCooldownSec <= 0 {
		c.Rhythm.BotChainCooldownSec = 600
	}
	if c.Rhythm.HushMinutes <= 0 {
		c.Rhythm.HushMinutes = 120
	}
	if c.Rhythm.ProactivePerHour <= 0 {
		c.Rhythm.ProactivePerHour = 6
	}
	if c.Rhythm.ProactiveMinGapSeconds <= 0 {
		c.Rhythm.ProactiveMinGapSeconds = 180
	}
	if c.Jargon.MaxInject <= 0 {
		c.Jargon.MaxInject = 6
	}
	if c.Jargon.MaxInjectChars <= 0 {
		c.Jargon.MaxInjectChars = 450
	}
	if strings.TrimSpace(c.Maid.Name) == "" {
		c.Maid.Name = "Mio"
	}
	if c.Maid.MaxConcurrent < 0 {
		c.Maid.MaxConcurrent = 3
	}
	if c.Maid.MaxConcurrent == 0 && c.Maid.IsEnabled() {
		c.Maid.MaxConcurrent = 3
	}
	if strings.TrimSpace(c.Maid.DefaultBackend) == "" {
		c.Maid.DefaultBackend = "native"
	}
	if c.Maid.MaxTokens <= 0 {
		c.Maid.MaxTokens = 4096
	}
	if c.Maid.TimeoutSeconds <= 0 {
		c.Maid.TimeoutSeconds = 900
	}
	if c.Maid.TimeoutSeconds > 3600 {
		c.Maid.TimeoutSeconds = 3600
	}
	if c.Maid.AskTimeoutSeconds <= 0 {
		c.Maid.AskTimeoutSeconds = 1800
	}
	if c.Maid.MaxSteps <= 0 {
		c.Maid.MaxSteps = 40
	}
	if c.Maid.MaxToolOutputRunes <= 0 {
		c.Maid.MaxToolOutputRunes = 10000
	}
	if c.Maid.SoftContextRunes <= 0 {
		c.Maid.SoftContextRunes = 64000
	}
	if c.Maid.HardContextRunes <= 0 {
		c.Maid.HardContextRunes = 100000
	}
	if c.Maid.HardContextRunes < c.Maid.SoftContextRunes+4000 {
		c.Maid.HardContextRunes = c.Maid.SoftContextRunes + 4000
	}
	if c.Maid.MaxVisionImages <= 0 {
		c.Maid.MaxVisionImages = 2
	}
	if strings.TrimSpace(c.Maid.WorkspaceDir) == "" {
		c.Maid.WorkspaceDir = filepath.Join(filepath.Dir(c.SeedDir), "workspace", "maid")
	}
	c.Maid.ProviderName = strings.TrimSpace(c.Maid.ProviderName)
	c.Maid.SharedUserMemory = strings.TrimSpace(c.Maid.SharedUserMemory)
	for i := range c.Maid.Providers {
		if strings.TrimSpace(c.Maid.Providers[i].Name) == "" {
			c.Maid.Providers[i].Name = fmt.Sprintf("maid-provider-%d", i+1)
		}
		c.Maid.Providers[i].BaseURL = strings.TrimRight(strings.TrimSpace(c.Maid.Providers[i].BaseURL), "/")
	}
	c.Art.BaseURL = strings.TrimRight(strings.TrimSpace(c.Art.BaseURL), "/")
	if c.Art.TimeoutSeconds <= 0 {
		c.Art.TimeoutSeconds = 150
	}
	if len(c.Art.GachaRatings) == 0 {
		c.Art.GachaRatings = []string{"G", "S", "Q"}
	}
	if c.Art.ZakoShare <= 0 || c.Art.ZakoShare > 1 {
		c.Art.ZakoShare = 0.90
	}
	if strings.TrimSpace(c.Art.OutputDir) == "" {
		c.Art.OutputDir = filepath.Join(filepath.Dir(c.SeedDir), "workspace", "generated")
	}
	c.Web.TavilyAPIKey = strings.TrimSpace(c.Web.TavilyAPIKey)
	c.Web.SearchEndpoint = strings.TrimRight(strings.TrimSpace(c.Web.SearchEndpoint), "/")
	c.Web.ProxyURL = strings.TrimSpace(c.Web.ProxyURL)
	if c.Web.TimeoutSeconds <= 0 {
		c.Web.TimeoutSeconds = 20
	}
	if c.NapCat.BubbleGapMs <= 0 {
		c.NapCat.BubbleGapMs = 550
	}
	switch strings.ToLower(strings.TrimSpace(c.NapCat.LongTextMode)) {
	case "", "auto", "card_and_forward":
		c.NapCat.LongTextMode = "card_and_forward"
	case "forward_only", "forward":
		c.NapCat.LongTextMode = "forward_only"
	case "off", "none", "disabled":
		c.NapCat.LongTextMode = "off"
	default:
		c.NapCat.LongTextMode = "card_and_forward"
	}
	c.NapCat.CardPython = strings.TrimSpace(c.NapCat.CardPython)
	if c.MasterID != "" && !c.IsMasterID(c.MasterID) {
		c.NapCat.MasterIDs = append(c.NapCat.MasterIDs, c.MasterID)
	}
	for i := range c.Providers {
		if strings.TrimSpace(c.Providers[i].Name) == "" {
			c.Providers[i].Name = fmt.Sprintf("provider-%d", i+1)
		}
		c.Providers[i].BaseURL = strings.TrimRight(strings.TrimSpace(c.Providers[i].BaseURL), "/")
	}
}

// IsMasterID reports whether userID belongs to Master.
func (c *Config) IsMasterID(userID string) bool {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return false
	}
	if uid == strings.TrimSpace(c.MasterID) {
		return true
	}
	for _, id := range c.NapCat.MasterIDs {
		if strings.TrimSpace(id) == uid {
			return true
		}
	}
	return false
}

// IsKnownBotID reports whether userID is explicitly configured as a known QQ bot.
func (c *Config) IsKnownBotID(userID string) bool {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return false
	}
	for _, id := range c.NapCat.KnownBotIDs {
		if strings.TrimSpace(id) == uid {
			return true
		}
	}
	return false
}

// IsWhitelistedBotID reports whether userID is a friendly bot allowed to bypass hard bot drop (original Yuki target.whitelist).
func (c *Config) IsWhitelistedBotID(userID string) bool {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return false
	}
	for _, id := range c.NapCat.BotWhitelist {
		if strings.TrimSpace(id) == uid {
			return true
		}
	}
	return false
}

// IsBotSender matches original Yuki's bot detection: display name contains "BOT" or "机器人",
// or userID is listed in known_bot_ids / bot_whitelist.
func (c *Config) IsBotSender(userID, displayName string) bool {
	if c.IsKnownBotID(userID) || c.IsWhitelistedBotID(userID) {
		return true
	}
	return strings.Contains(displayName, "BOT") || strings.Contains(displayName, "机器人")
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
