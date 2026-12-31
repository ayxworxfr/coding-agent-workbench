package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config is the complete runtime configuration. Everything comes from the
// environment so a systemd EnvironmentFile or a .env loader can provide it.
type Config struct {
	Workbench Workbench
	Feishu    Feishu
	Telegram  Telegram
	Agent     Agent
}

type Workbench struct {
	Listen          string
	DBPath          string
	Workdir         string
	LogLevel        string
	LogFormat       string
	StreamInterval  time.Duration
	ApprovalTimeout time.Duration
	RunTimeout      time.Duration
	MaxFileBytes    int64
	RetentionDays   int
	Schedules       string
	MCPToken        string
}

// GenerateToken returns a random 32-byte hex bearer token for the loopback
// task control plane. The value is never persisted or logged.
func GenerateToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate MCP token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

type Feishu struct {
	AppID          string
	AppSecret      string
	AllowedOpenIDs []string
	RequireMention bool
}

func (f Feishu) Enabled() bool { return f.AppID != "" && f.AppSecret != "" }

type Telegram struct {
	BotToken       string
	AllowedUserIDs []int64
}

func (t Telegram) Enabled() bool { return t.BotToken != "" }

const (
	BackendOpenCode   = "opencode"
	BackendClaudeCode = "claudecode"
)

// Agent holds the kernel selection plus each adapter's own settings. Keeping
// the backend-specific knobs in sub-structs means the service only depends on
// Backend and StartupTimeout.
type Agent struct {
	Backend        string
	StartupTimeout time.Duration
	OpenCode       OpenCode
	ClaudeCode     ClaudeCode
}

type OpenCode struct {
	BaseURL        string
	Username       string
	Password       string
	Provider       string
	Model          string
	AuthProvider   string
	APIKey         string
	RequestTimeout time.Duration
}

// ModelPricing is the USD price per million tokens used to compute Claude
// Code costs when the CLI does not recognize the model ID.
type ModelPricing struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite"`
}

type ClaudeCode struct {
	Binary          string
	Model           string
	PermissionMode  string
	AllowedTools    []string
	DisallowedTools []string
	ModelPricing    map[string]ModelPricing
	// MCP holds runtime parameters used to build the per-launch MCP config.
	MCP *MCPServer
}

// MCPServer describes how a kernel launch reaches the workbench MCP server.
// The JSON config is built per launch so it can carry the calling task ID.
type MCPServer struct {
	Executable string
	Addr       string
	Token      string
}

// Load reads and validates the configuration. Only fields required by an
// enabled channel are mandatory; a workbench with no channels still serves
// /healthz, which is useful while bringing a host up.
func Load() (Config, error) {
	loadDotEnv()
	retentionDays, err := parseRetentionDays(env("WORKBENCH_RETENTION_DAYS", ""))
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		Workbench: Workbench{
			Listen:          env("WORKBENCH_LISTEN", "127.0.0.1:8090"),
			DBPath:          env("WORKBENCH_DB", "./data/workbench.db"),
			Workdir:         env("WORKBENCH_WORKDIR", "."),
			LogLevel:        strings.ToLower(env("WORKBENCH_LOG_LEVEL", "info")),
			LogFormat:       strings.ToLower(env("WORKBENCH_LOG_FORMAT", "json")),
			StreamInterval:  envDuration("WORKBENCH_STREAM_INTERVAL", 1500*time.Millisecond),
			ApprovalTimeout: envDuration("WORKBENCH_APPROVAL_TIMEOUT", 10*time.Minute),
			RunTimeout:      envDuration("WORKBENCH_RUN_TIMEOUT", 2*time.Hour),
			MaxFileBytes:    envInt64("WORKBENCH_MAX_FILE_BYTES", 20<<20),
			RetentionDays:   retentionDays,
			Schedules:       env("WORKBENCH_SCHEDULES", ""),
			MCPToken:        env("WORKBENCH_MCP_TOKEN", ""),
		},
		Feishu: Feishu{
			AppID:          env("FEISHU_APP_ID", ""),
			AppSecret:      env("FEISHU_APP_SECRET", ""),
			AllowedOpenIDs: envList("FEISHU_ALLOWED_OPEN_IDS"),
			RequireMention: envBool("FEISHU_REQUIRE_MENTION", true),
		},
		Telegram: Telegram{
			BotToken: env("TELEGRAM_BOT_TOKEN", ""),
		},
		Agent: Agent{
			Backend:        strings.ToLower(env("WORKBENCH_AGENT", BackendClaudeCode)),
			StartupTimeout: envDuration("AGENT_STARTUP_TIMEOUT", envDuration("OPENCODE_STARTUP_TIMEOUT", 60*time.Second)),
			OpenCode: OpenCode{
				BaseURL:        strings.TrimRight(env("OPENCODE_BASE_URL", "http://127.0.0.1:4096"), "/"),
				Username:       env("OPENCODE_USERNAME", env("OPENCODE_SERVER_USERNAME", "")),
				Password:       env("OPENCODE_PASSWORD", env("OPENCODE_SERVER_PASSWORD", "")),
				Provider:       env("OPENCODE_PROVIDER", "deepseek"),
				Model:          env("OPENCODE_MODEL", ""),
				AuthProvider:   env("OPENCODE_AUTH_PROVIDER", "deepseek"),
				APIKey:         env("OPENCODE_API_KEY", env("DEEPSEEK_API_KEY", "")),
				RequestTimeout: envDuration("OPENCODE_REQUEST_TIMEOUT", 30*time.Second),
			},
			ClaudeCode: ClaudeCode{
				Binary:          env("CLAUDE_BIN", "claude"),
				Model:           env("CLAUDE_MODEL", ""),
				AllowedTools:    envList("CLAUDE_ALLOWED_TOOLS"),
				DisallowedTools: envList("CLAUDE_DISALLOWED_TOOLS"),
			},
		},
	}

	if cfg.Workbench.Workdir == "" {
		cfg.Workbench.Workdir = "."
	}
	abs, err := filepath.Abs(cfg.Workbench.Workdir)
	if err != nil {
		return Config{}, fmt.Errorf("resolve WORKBENCH_WORKDIR: %w", err)
	}
	cfg.Workbench.Workdir = abs
	if err := os.MkdirAll(abs, 0o750); err != nil {
		return Config{}, fmt.Errorf("create WORKBENCH_WORKDIR %s: %w", abs, err)
	}

	if raw := env("TELEGRAM_ALLOWED_USER_IDS", ""); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			id, err := strconv.ParseInt(part, 10, 64)
			if err != nil {
				return Config{}, fmt.Errorf("TELEGRAM_ALLOWED_USER_IDS: %q is not a numeric user id", part)
			}
			cfg.Telegram.AllowedUserIDs = append(cfg.Telegram.AllowedUserIDs, id)
		}
	}

	if cfg.Feishu.AppID != "" && cfg.Feishu.AppSecret == "" {
		return Config{}, fmt.Errorf("FEISHU_APP_SECRET is required when FEISHU_APP_ID is set")
	}
	if cfg.Feishu.AppSecret != "" && cfg.Feishu.AppID == "" {
		return Config{}, fmt.Errorf("FEISHU_APP_ID is required when FEISHU_APP_SECRET is set")
	}
	switch cfg.Workbench.LogFormat {
	case "json", "text":
	default:
		return Config{}, fmt.Errorf("WORKBENCH_LOG_FORMAT must be json or text")
	}
	switch cfg.Agent.Backend {
	case BackendOpenCode, BackendClaudeCode:
	default:
		return Config{}, fmt.Errorf("WORKBENCH_AGENT must be %s or %s", BackendOpenCode, BackendClaudeCode)
	}
	mode, err := parseClaudePermissionMode(env("CLAUDE_PERMISSION_MODE", ""))
	if err != nil {
		return Config{}, err
	}
	cfg.Agent.ClaudeCode.PermissionMode = mode
	pricing, err := parseModelPricing(env("CLAUDE_MODEL_PRICING", ""))
	if err != nil {
		return Config{}, err
	}
	cfg.Agent.ClaudeCode.ModelPricing = pricing
	return cfg, nil
}

func parseModelPricing(raw string) (map[string]ModelPricing, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var pricing map[string]ModelPricing
	if err := dec.Decode(&pricing); err != nil {
		return nil, fmt.Errorf("CLAUDE_MODEL_PRICING: %w", err)
	}
	if len(pricing) == 0 {
		return nil, nil
	}
	for model, p := range pricing {
		if strings.TrimSpace(model) == "" {
			return nil, fmt.Errorf("CLAUDE_MODEL_PRICING: model id is empty")
		}
		if p.Input < 0 || p.Output < 0 || p.CacheRead < 0 || p.CacheWrite < 0 {
			return nil, fmt.Errorf("CLAUDE_MODEL_PRICING: %s has a negative rate", model)
		}
	}
	return pricing, nil
}

func parseRetentionDays(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 30, nil
	}
	days, err := strconv.Atoi(raw)
	if err != nil || days < 0 {
		return 0, fmt.Errorf("WORKBENCH_RETENTION_DAYS must be a non-negative integer")
	}
	return days, nil
}

// parseClaudePermissionMode accepts the option names from `claude --help` in
// any letter case and returns the spelling the CLI expects.
func parseClaudePermissionMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "acceptedits":
		return "acceptEdits", nil
	case "bypasspermissions":
		return "bypassPermissions", nil
	case "auto":
		return "auto", nil
	case "manual", "default":
		return "manual", nil
	case "dontask":
		return "dontAsk", nil
	case "plan":
		return "plan", nil
	default:
		return "", fmt.Errorf("CLAUDE_PERMISSION_MODE must be one of acceptEdits, auto, bypassPermissions, manual, dontAsk, plan")
	}
}

// loadDotEnv makes `make run` and a directly executed binary behave the same
// as a systemd EnvironmentFile. Existing process variables always win, so
// `FOO=bar ./workbench` still overrides .env.
func loadDotEnv() {
	path := strings.TrimSpace(os.Getenv("WORKBENCH_ENV_FILE"))
	if path == "" {
		if _, err := os.Stat(".env"); err == nil {
			path = ".env"
		}
	}
	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 {
			if (value[0] == '"' && value[len(value)-1] == '"') || (value[0] == '\'' && value[len(value)-1] == '\'') {
				value = value[1 : len(value)-1]
			}
		}
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, value)
		}
	}
}

func env(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok {
		return strings.TrimSpace(v)
	}
	return fallback
}

func envList(key string) []string {
	raw := env(key, "")
	if raw == "" {
		return nil
	}
	out := make([]string, 0, 4)
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func envBool(key string, fallback bool) bool {
	raw := strings.ToLower(env(key, ""))
	switch raw {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

func envDuration(key string, fallback time.Duration) time.Duration {
	raw := env(key, "")
	if raw == "" {
		return fallback
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return fallback
	}
	return d
}

func envInt64(key string, fallback int64) int64 {
	raw := env(key, "")
	if raw == "" {
		return fallback
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}
