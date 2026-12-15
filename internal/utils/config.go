// Package utils contains configuration loading and structured logging helpers.
package utils

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/mitchellh/mapstructure"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

// Config is the complete gateway configuration, loaded from YAML and
// overridable through HELLM_* environment variables (12-factor app).
type Config struct {
	Server    ServerConfig              `mapstructure:"server"`
	Database  DatabaseConfig            `mapstructure:"database"`
	Auth      AuthConfig                `mapstructure:"auth"`
	Plans     map[string]PlanConfig     `mapstructure:"plans"`
	Providers map[string]ProviderConfig `mapstructure:"providers"`
	Routing   RoutingConfig             `mapstructure:"routing"`
	Billing   BillingConfig             `mapstructure:"billing"`
	RAG       RAGConfig                 `mapstructure:"rag"`
	MCP       MCPConfig                 `mapstructure:"mcp"`
	Agent     AgentConfig               `mapstructure:"agent"`
	RateLimit RateLimitConfig           `mapstructure:"rate_limit"`
	Log       LogConfig                 `mapstructure:"log"`
}

type ServerConfig struct {
	Addr            string `mapstructure:"addr"`
	ReadTimeoutSec  int    `mapstructure:"read_timeout_seconds"`
	WriteTimeoutSec int    `mapstructure:"write_timeout_seconds"`
	IdleTimeoutSec  int    `mapstructure:"idle_timeout_seconds"`
	MaxBodyBytes    int64  `mapstructure:"max_body_bytes"`
}

type DatabaseConfig struct {
	// AuditPath is an append-only JSONL audit log (immutable by convention).
	AuditPath string `mapstructure:"audit_path"`
}

type AuthConfig struct {
	JWTSecret  string            `mapstructure:"jwt_secret"`
	AdminKey   string            `mapstructure:"admin_key"`
	Workspaces []WorkspaceConfig `mapstructure:"workspaces"`
}

type WorkspaceConfig struct {
	ID         string `mapstructure:"id"`
	Name       string `mapstructure:"name"`
	OwnerID    string `mapstructure:"owner_id"`
	Type       string `mapstructure:"type"`
	Plan       string `mapstructure:"plan"`
	APIKey     string `mapstructure:"api_key"`
	Members    int    `mapstructure:"members"`
	TokenLimit int64  `mapstructure:"token_limit"`
}

type PlanConfig struct {
	TokenLimit int64 `mapstructure:"token_limit"` // per cycle, <=0 means unlimited
	PerMember  bool  `mapstructure:"per_member"`
	Workspaces int   `mapstructure:"workspaces"`
	CycleDays  int   `mapstructure:"cycle_days"`
}

type ProviderConfig struct {
	Type     string            `mapstructure:"type"` // openai | anthropic
	BaseURL  string            `mapstructure:"base_url"`
	APIKey   string            `mapstructure:"api_key"`
	Models   []string          `mapstructure:"models"`
	Local    bool              `mapstructure:"local"`
	Priority int               `mapstructure:"priority"`
	Headers  map[string]string `mapstructure:"headers"`
	Timeout  int               `mapstructure:"timeout_seconds"`
}

type RoutingConfig struct {
	AliasesFile        string            `mapstructure:"aliases_file"`
	LocalFirst         map[string]string `mapstructure:"local_first"`
	CloudFallback      map[string]string `mapstructure:"cloud_fallback"`
	TierDown           map[string]string `mapstructure:"tier_down"`
	LatencyThresholdMS int               `mapstructure:"latency_threshold_ms"`
	HealthTTLSec       int               `mapstructure:"health_ttl_seconds"`
}

type BillingConfig struct {
	RemoteURL    string `mapstructure:"remote_url"`
	RemoteKey    string `mapstructure:"remote_key"`
	DefaultCap   int    `mapstructure:"default_completion_tokens"`
	RemoteTTLSec int    `mapstructure:"remote_ttl_seconds"`
}

type EmbedderConfig struct {
	Type    string `mapstructure:"type"` // ollama | openai | hash
	BaseURL string `mapstructure:"base_url"`
	APIKey  string `mapstructure:"api_key"`
	Model   string `mapstructure:"model"`
	Dims    int    `mapstructure:"dims"`
}

type RAGConfig struct {
	DoclingURL       string         `mapstructure:"docling_url"`
	Embedder         EmbedderConfig `mapstructure:"embedder"`
	ChunkSize        int            `mapstructure:"chunk_size"`
	ChunkOverlap     int            `mapstructure:"chunk_overlap"`
	TopK             int            `mapstructure:"top_k"`
	ScoreThreshold   float64        `mapstructure:"score_threshold"`
	MaxDocumentBytes int64          `mapstructure:"max_document_bytes"`
}

type MCPServerConfig struct {
	Name    string            `mapstructure:"name"`
	URL     string            `mapstructure:"url"`
	Headers map[string]string `mapstructure:"headers"`
	// Workspaces limits the server to specific workspaces; empty means all.
	Workspaces []string `mapstructure:"workspaces"`
}

type MCPConfig struct {
	Servers []MCPServerConfig `mapstructure:"servers"`
	// BillingURL is the HeLLM MCP Server used for remote billing tools.
	BillingURL string `mapstructure:"billing_url"`
	BillingKey string `mapstructure:"billing_key"`
	SearchURL  string `mapstructure:"search_url"`
	SearchKey  string `mapstructure:"search_key"`
}

type AgentConfig struct {
	MaxIterations     int    `mapstructure:"max_iterations"`
	MaxTokensPerStep  int    `mapstructure:"max_tokens_per_step"`
	TimeoutSeconds    int    `mapstructure:"timeout_seconds"`
	DefaultModel      string `mapstructure:"default_model"`
	AgentSystemPrompt string `mapstructure:"system_prompt"`
}

type RateLimitConfig struct {
	RequestsPerSecond float64 `mapstructure:"requests_per_second"`
	Burst             int     `mapstructure:"burst"`
	Enabled           bool    `mapstructure:"enabled"`
}

type LogConfig struct {
	Level string `mapstructure:"level"`
}

// LoadConfig reads a YAML config, expands ${ENV} references, applies HELLM_*
// environment overrides and validates required fields.
func LoadConfig(path string) (*Config, error) {
	if path == "" {
		path = os.Getenv("HELLM_CONFIG")
	}
	if path == "" {
		path = "configs/config.yaml"
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	expanded := os.ExpandEnv(string(raw))

	// yaml.v3 is used instead of viper's config reader because viper splits
	// map keys on dots, which corrupts local model names like "qwen2.5:32b".
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(expanded), &doc); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	var cfg Config
	decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		Result:           &cfg,
		TagName:          "mapstructure",
		WeaklyTypedInput: true,
	})
	if err != nil {
		return nil, fmt.Errorf("config decoder: %w", err)
	}
	if err := decoder.Decode(doc); err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}

	// Viper provides 12-factor environment overrides for the most common
	// operational settings (HELLM_SERVER_ADDR, HELLM_LOG_LEVEL, ...).
	v := viper.New()
	v.SetEnvPrefix("HELLM")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()
	applyEnv := func(key string, dst *string) {
		if value := v.GetString(key); value != "" {
			*dst = value
		}
	}
	applyEnv("server.addr", &cfg.Server.Addr)
	applyEnv("log.level", &cfg.Log.Level)
	applyEnv("database.audit_path", &cfg.Database.AuditPath)
	applyEnv("auth.jwt_secret", &cfg.Auth.JWTSecret)
	applyEnv("auth.admin_key", &cfg.Auth.AdminKey)
	applyEnv("billing.remote_url", &cfg.Billing.RemoteURL)
	applyEnv("billing.remote_key", &cfg.Billing.RemoteKey)
	applyEnv("rag.docling_url", &cfg.RAG.DoclingURL)
	applyEnv("mcp.search_url", &cfg.MCP.SearchURL)
	applyEnv("mcp.search_key", &cfg.MCP.SearchKey)

	// 9Router base URL uses its own NINEROUTER_* variable (not HELLM_*) so the
	// same value can be shared with the 9router CLI and other clients.
	if value := os.Getenv("NINEROUTER_BASE_URL"); value != "" {
		if pc, ok := cfg.Providers["nine_router"]; ok {
			pc.BaseURL = value
			cfg.Providers["nine_router"] = pc
		}
	}

	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) applyDefaults() {
	if c.Server.Addr == "" {
		c.Server.Addr = ":8080"
	}
	if c.Server.ReadTimeoutSec <= 0 {
		c.Server.ReadTimeoutSec = 30
	}
	if c.Server.WriteTimeoutSec <= 0 {
		c.Server.WriteTimeoutSec = 300 // LLM streams can be long-lived
	}
	if c.Server.IdleTimeoutSec <= 0 {
		c.Server.IdleTimeoutSec = 120
	}
	if c.Server.MaxBodyBytes <= 0 {
		c.Server.MaxBodyBytes = 32 << 20
	}
	if c.Database.AuditPath == "" {
		c.Database.AuditPath = "data/audit.jsonl"
	}
	if len(c.Plans) == 0 {
		c.Plans = map[string]PlanConfig{
			"personal":   {TokenLimit: 10_000_000, CycleDays: 7},
			"org":        {TokenLimit: 10_000_000, PerMember: true, CycleDays: 7},
			"enterprise": {TokenLimit: 0, CycleDays: 7},
		}
	}
	for name, plan := range c.Plans {
		if plan.CycleDays <= 0 {
			plan.CycleDays = 7
			c.Plans[name] = plan
		}
	}
	if c.Routing.HealthTTLSec <= 0 {
		c.Routing.HealthTTLSec = 15
	}
	if c.Routing.LatencyThresholdMS <= 0 {
		c.Routing.LatencyThresholdMS = 8000
	}
	if c.Billing.DefaultCap <= 0 {
		c.Billing.DefaultCap = 1024
	}
	if c.RAG.ChunkSize <= 0 {
		c.RAG.ChunkSize = 512
	}
	if c.RAG.ChunkOverlap < 0 {
		c.RAG.ChunkOverlap = 0
	}
	if c.RAG.ChunkOverlap >= c.RAG.ChunkSize {
		c.RAG.ChunkOverlap = c.RAG.ChunkSize / 8
	}
	if c.RAG.TopK <= 0 {
		c.RAG.TopK = 5
	}
	if c.RAG.ScoreThreshold <= 0 {
		c.RAG.ScoreThreshold = 0.25
	}
	if c.RAG.MaxDocumentBytes <= 0 {
		c.RAG.MaxDocumentBytes = 32 << 20
	}
	if c.Agent.MaxIterations <= 0 {
		c.Agent.MaxIterations = 10
	}
	if c.Agent.MaxTokensPerStep <= 0 {
		c.Agent.MaxTokensPerStep = 2000
	}
	if c.Agent.TimeoutSeconds <= 0 {
		c.Agent.TimeoutSeconds = 300
	}
	if c.Agent.DefaultModel == "" {
		c.Agent.DefaultModel = "fast"
	}
	if c.RateLimit.Burst <= 0 {
		c.RateLimit.Burst = 60
	}
	if c.RateLimit.RequestsPerSecond <= 0 {
		c.RateLimit.RequestsPerSecond = 20
	}
	if c.Log.Level == "" {
		c.Log.Level = "info"
	}
}

// Validate rejects configurations that cannot boot safely.
func (c *Config) Validate() error {
	if len(c.Auth.Workspaces) == 0 {
		return fmt.Errorf("auth.workspaces: at least one workspace is required")
	}
	seen := map[string]bool{}
	for i, ws := range c.Auth.Workspaces {
		if ws.ID == "" {
			return fmt.Errorf("auth.workspaces[%d].id is required", i)
		}
		if seen[ws.ID] {
			return fmt.Errorf("auth.workspaces: duplicate workspace id %q", ws.ID)
		}
		seen[ws.ID] = true
		if ws.APIKey == "" {
			return fmt.Errorf("auth.workspaces[%d].api_key is required", i)
		}
		if ws.Plan == "" {
			ws.Plan = "personal"
			c.Auth.Workspaces[i] = ws
		}
		if _, ok := c.Plans[ws.Plan]; !ok {
			return fmt.Errorf("auth.workspaces[%d]: unknown plan %q", i, ws.Plan)
		}
	}
	for name, p := range c.Providers {
		if p.BaseURL == "" {
			return fmt.Errorf("providers.%s.base_url is required", name)
		}
	}
	return nil
}

// DefaultTimeout returns a sane provider timeout.
func (p ProviderConfig) DefaultTimeout() time.Duration {
	if p.Timeout > 0 {
		return time.Duration(p.Timeout) * time.Second
	}
	return 120 * time.Second
}

// LoadAliases reads the model alias file (model_aliases.yaml).
func LoadAliases(path string) (map[string]string, error) {
	if path == "" {
		return map[string]string{}, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read aliases %s: %w", path, err)
	}
	var doc struct {
		Aliases map[string]string `yaml:"aliases"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse aliases: %w", err)
	}
	if doc.Aliases == nil {
		doc.Aliases = map[string]string{}
	}
	return doc.Aliases, nil
}
