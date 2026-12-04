package config

import (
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

type Agent struct {
	BaseURL        string
	Username       string
	Password       string
	Provider       string
	Model          string
	AuthProvider   string
	APIKey         string
	RequestTimeout time.Duration
	StartupTimeout time.Duration
}

// Load reads and validates the configuration. Only fields required by an
// enabled channel are mandatory; a workbench with no channels still serves
// /healthz, which is useful while bringing a host up.
func Load() (Config, error) {
	loadDotEnv()
	cfg := Config{
		Workbench: Workbench{
			Listen:          env("WORKBENCH_LISTEN", "127.0.0.1:8090"),
			DBPath:          env("WORKBENCH_DB", "./data/workbench.db"),
			Workdir:         env("WORKBENCH_WORKDIR", "."),
			LogLevel:        strings.ToLower(env("WORKBENCH_LOG_LEVEL", "info")),
			LogFormat:       strings.ToLower(env("WORKBENCH_LOG_FORMAT", "json")),
			StreamInterval:  envDuration("WORKBENCH_STREAM_INTERVAL", 1500*time.Millisecond),
			ApprovalTimeout: envDuration("WORKBENCH_APPROVAL_TIMEOUT", 10*time.Minute),
			RunTimeout:      envDuration("WORKBENCH_RUN_TIMEOUT", 30*time.Minute),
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
			BaseURL:        strings.TrimRight(env("OPENCODE_BASE_URL", "http://127.0.0.1:4096"), "/"),
			Username:       env("OPENCODE_USERNAME", env("OPENCODE_SERVER_USERNAME", "")),
			Password:       env("OPENCODE_PASSWORD", env("OPENCODE_SERVER_PASSWORD", "")),
			Provider:       env("OPENCODE_PROVIDER", "deepseek"),
			Model:          env("OPENCODE_MODEL", ""),
			AuthProvider:   env("OPENCODE_AUTH_PROVIDER", "deepseek"),
			APIKey:         env("OPENCODE_API_KEY", env("DEEPSEEK_API_KEY", "")),
			RequestTimeout: envDuration("OPENCODE_REQUEST_TIMEOUT", 30*time.Second),
			StartupTimeout: envDuration("OPENCODE_STARTUP_TIMEOUT", 60*time.Second),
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
	return cfg, nil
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
