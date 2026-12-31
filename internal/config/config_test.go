package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMain clears workbench variables inherited from the developer's shell so
// defaults and dotenv behaviour are tested in isolation.
func TestMain(m *testing.M) {
	for _, key := range []string{
		"WORKBENCH_LISTEN", "WORKBENCH_DB", "WORKBENCH_WORKDIR",
		"WORKBENCH_LOG_LEVEL", "WORKBENCH_LOG_FORMAT",
		"WORKBENCH_STREAM_INTERVAL", "WORKBENCH_APPROVAL_TIMEOUT",
		"WORKBENCH_RUN_TIMEOUT", "WORKBENCH_MAX_FILE_BYTES",
		"WORKBENCH_RETENTION_DAYS", "WORKBENCH_SCHEDULES",
		"WORKBENCH_MCP_TOKEN",
		"WORKBENCH_ENV_FILE", "WORKBENCH_AGENT",
		"FEISHU_APP_ID", "FEISHU_APP_SECRET", "FEISHU_ALLOWED_OPEN_IDS",
		"FEISHU_REQUIRE_MENTION",
		"TELEGRAM_BOT_TOKEN", "TELEGRAM_ALLOWED_USER_IDS",
		"AGENT_STARTUP_TIMEOUT", "OPENCODE_STARTUP_TIMEOUT",
		"OPENCODE_BASE_URL", "OPENCODE_USERNAME", "OPENCODE_SERVER_USERNAME",
		"OPENCODE_PASSWORD", "OPENCODE_SERVER_PASSWORD", "OPENCODE_PROVIDER",
		"OPENCODE_MODEL", "OPENCODE_AUTH_PROVIDER", "OPENCODE_API_KEY",
		"DEEPSEEK_API_KEY", "OPENCODE_REQUEST_TIMEOUT",
		"CLAUDE_BIN", "CLAUDE_MODEL", "CLAUDE_ALLOWED_TOOLS",
		"CLAUDE_DISALLOWED_TOOLS", "CLAUDE_PERMISSION_MODE",
		"CLAUDE_MODEL_PRICING",
	} {
		_ = os.Unsetenv(key)
	}
	os.Exit(m.Run())
}

func TestLoadDefaults(t *testing.T) {
	t.Setenv("WORKBENCH_WORKDIR", t.TempDir())
	t.Setenv("WORKBENCH_ENV_FILE", filepath.Join(t.TempDir(), "missing"))
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Workbench.Listen != "127.0.0.1:8090" {
		t.Fatalf("listen = %q", cfg.Workbench.Listen)
	}
	if cfg.Workbench.StreamInterval != 1500*time.Millisecond {
		t.Fatalf("stream interval = %s", cfg.Workbench.StreamInterval)
	}
	if cfg.Workbench.MaxFileBytes != 20<<20 {
		t.Fatalf("max file bytes = %d", cfg.Workbench.MaxFileBytes)
	}
	if cfg.Workbench.RunTimeout != 2*time.Hour {
		t.Fatalf("run timeout = %s", cfg.Workbench.RunTimeout)
	}
	if cfg.Workbench.RetentionDays != 30 {
		t.Fatalf("retention days = %d", cfg.Workbench.RetentionDays)
	}
	if cfg.Workbench.Schedules != "" {
		t.Fatalf("schedules default = %q", cfg.Workbench.Schedules)
	}
	t.Setenv("WORKBENCH_SCHEDULES", "/etc/workbench/schedules.json")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("load with schedules: %v", err)
	}
	if cfg.Workbench.Schedules != "/etc/workbench/schedules.json" {
		t.Fatalf("schedules = %q", cfg.Workbench.Schedules)
	}
	t.Setenv("WORKBENCH_MAX_FILE_BYTES", "1048576")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("load with max file bytes: %v", err)
	}
	if cfg.Workbench.MaxFileBytes != 1<<20 {
		t.Fatalf("configured max file bytes = %d", cfg.Workbench.MaxFileBytes)
	}
	if cfg.Agent.Backend != BackendClaudeCode {
		t.Fatalf("agent backend = %q", cfg.Agent.Backend)
	}
	if cfg.Agent.OpenCode.BaseURL != "http://127.0.0.1:4096" {
		t.Fatalf("agent base = %q", cfg.Agent.OpenCode.BaseURL)
	}
	if cfg.Agent.ClaudeCode.Binary != "claude" || cfg.Agent.ClaudeCode.PermissionMode != "acceptEdits" {
		t.Fatalf("claude defaults = %+v", cfg.Agent.ClaudeCode)
	}
	if !cfg.Feishu.RequireMention {
		t.Fatal("FEISHU_REQUIRE_MENTION should default to true")
	}
}

func TestLoadClaudeBackend(t *testing.T) {
	t.Setenv("WORKBENCH_WORKDIR", t.TempDir())
	t.Setenv("WORKBENCH_ENV_FILE", filepath.Join(t.TempDir(), "missing"))
	t.Setenv("WORKBENCH_AGENT", " ClaudeCode ")
	t.Setenv("CLAUDE_BIN", "/opt/claude")
	t.Setenv("CLAUDE_MODEL", "sonnet")
	t.Setenv("CLAUDE_PERMISSION_MODE", "acceptedits")
	t.Setenv("CLAUDE_ALLOWED_TOOLS", "Bash(git *), Read")
	t.Setenv("CLAUDE_DISALLOWED_TOOLS", "WebFetch")
	t.Setenv("AGENT_STARTUP_TIMEOUT", "45s")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agent.Backend != BackendClaudeCode {
		t.Fatalf("backend = %q", cfg.Agent.Backend)
	}
	cc := cfg.Agent.ClaudeCode
	if cc.Binary != "/opt/claude" || cc.Model != "sonnet" || cc.PermissionMode != "acceptEdits" {
		t.Fatalf("claude config = %+v", cc)
	}
	if len(cc.AllowedTools) != 2 || cc.AllowedTools[0] != "Bash(git *)" || cc.AllowedTools[1] != "Read" {
		t.Fatalf("allowed tools = %+v", cc.AllowedTools)
	}
	if len(cc.DisallowedTools) != 1 || cc.DisallowedTools[0] != "WebFetch" {
		t.Fatalf("disallowed tools = %+v", cc.DisallowedTools)
	}
	if cfg.Agent.StartupTimeout != 45*time.Second {
		t.Fatalf("startup timeout = %s", cfg.Agent.StartupTimeout)
	}
}

func TestLoadDefaultPermissionModeAlias(t *testing.T) {
	t.Setenv("WORKBENCH_WORKDIR", t.TempDir())
	t.Setenv("WORKBENCH_ENV_FILE", filepath.Join(t.TempDir(), "missing"))
	t.Setenv("CLAUDE_PERMISSION_MODE", "default")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agent.ClaudeCode.PermissionMode != "manual" {
		t.Fatalf("permission mode = %q", cfg.Agent.ClaudeCode.PermissionMode)
	}
	t.Setenv("CLAUDE_PERMISSION_MODE", "bypassPermissions")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agent.ClaudeCode.PermissionMode != "bypassPermissions" {
		t.Fatalf("permission mode = %q", cfg.Agent.ClaudeCode.PermissionMode)
	}
}

func TestLoadRetentionDays(t *testing.T) {
	t.Setenv("WORKBENCH_WORKDIR", t.TempDir())
	t.Setenv("WORKBENCH_ENV_FILE", filepath.Join(t.TempDir(), "missing"))
	t.Setenv("WORKBENCH_RETENTION_DAYS", "0")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workbench.RetentionDays != 0 {
		t.Fatalf("retention days = %d", cfg.Workbench.RetentionDays)
	}
	t.Setenv("WORKBENCH_RETENTION_DAYS", "-1")
	if _, err := Load(); err == nil {
		t.Fatal("expected an error for negative retention days")
	}
}

func TestLoadClaudeModelPricing(t *testing.T) {
	t.Setenv("WORKBENCH_WORKDIR", t.TempDir())
	t.Setenv("WORKBENCH_ENV_FILE", filepath.Join(t.TempDir(), "missing"))
	t.Setenv("CLAUDE_MODEL_PRICING", `{"deepseek-flash":{"input":0.15,"output":0.6,"cacheRead":0.003,"cacheWrite":0.15}}`)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	price, ok := cfg.Agent.ClaudeCode.ModelPricing["deepseek-flash"]
	if !ok || price.Input != 0.15 || price.Output != 0.6 || price.CacheRead != 0.003 || price.CacheWrite != 0.15 {
		t.Fatalf("pricing = %+v", cfg.Agent.ClaudeCode.ModelPricing)
	}
	t.Setenv("CLAUDE_MODEL_PRICING", `{"deepseek-flash":{"input":-1}}`)
	if _, err := Load(); err == nil {
		t.Fatal("expected an error for negative model pricing")
	}
	t.Setenv("CLAUDE_MODEL_PRICING", `{"deepseek-flash":{"input":1,"bogus":2}}`)
	if _, err := Load(); err == nil {
		t.Fatal("expected an error for an unknown pricing field")
	}
}

func TestLoadRejectsBadAgentSettings(t *testing.T) {
	t.Setenv("WORKBENCH_WORKDIR", t.TempDir())
	t.Setenv("WORKBENCH_ENV_FILE", filepath.Join(t.TempDir(), "missing"))
	t.Setenv("WORKBENCH_AGENT", "cursor")
	if _, err := Load(); err == nil {
		t.Fatal("expected an error for an unknown backend")
	}
	t.Setenv("WORKBENCH_AGENT", BackendClaudeCode)
	t.Setenv("CLAUDE_PERMISSION_MODE", "yolo")
	if _, err := Load(); err == nil {
		t.Fatal("expected an error for an unknown permission mode")
	}
}

func TestLoadStartupTimeoutFallback(t *testing.T) {
	t.Setenv("WORKBENCH_WORKDIR", t.TempDir())
	t.Setenv("WORKBENCH_ENV_FILE", filepath.Join(t.TempDir(), "missing"))
	t.Setenv("OPENCODE_STARTUP_TIMEOUT", "25s")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agent.StartupTimeout != 25*time.Second {
		t.Fatalf("startup timeout = %s", cfg.Agent.StartupTimeout)
	}
}

func TestLoadRejectsPartialFeishu(t *testing.T) {
	t.Setenv("WORKBENCH_WORKDIR", t.TempDir())
	t.Setenv("WORKBENCH_ENV_FILE", filepath.Join(t.TempDir(), "missing"))
	t.Setenv("FEISHU_APP_ID", "cli_x")
	t.Setenv("FEISHU_APP_SECRET", "")
	if _, err := Load(); err == nil {
		t.Fatal("expected error for app id without secret")
	}
}

func TestLoadTelegramIDs(t *testing.T) {
	t.Setenv("WORKBENCH_WORKDIR", t.TempDir())
	t.Setenv("WORKBENCH_ENV_FILE", filepath.Join(t.TempDir(), "missing"))
	t.Setenv("TELEGRAM_ALLOWED_USER_IDS", "42, 43")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Telegram.AllowedUserIDs) != 2 || cfg.Telegram.AllowedUserIDs[1] != 43 {
		t.Fatalf("ids = %+v", cfg.Telegram.AllowedUserIDs)
	}
	t.Setenv("TELEGRAM_ALLOWED_USER_IDS", "not-a-number")
	if _, err := Load(); err == nil {
		t.Fatal("expected error for invalid telegram id")
	}
}

func TestLoadDotEnvDoesNotOverrideProcessEnv(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, ".env")
	if err := os.WriteFile(envFile, []byte("WORKBENCH_LISTEN=127.0.0.1:9999\nFEISHU_APP_ID=from-file\nFEISHU_APP_SECRET=from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WORKBENCH_ENV_FILE", envFile)
	t.Setenv("WORKBENCH_WORKDIR", t.TempDir())
	t.Setenv("WORKBENCH_LISTEN", "127.0.0.1:7777")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workbench.Listen != "127.0.0.1:7777" {
		t.Fatalf("process env was overridden: %q", cfg.Workbench.Listen)
	}
	if cfg.Feishu.AppID != "from-file" {
		t.Fatalf("dotenv was not loaded: %q", cfg.Feishu.AppID)
	}
}

func TestLoadMCPToken(t *testing.T) {
	t.Setenv("WORKBENCH_WORKDIR", t.TempDir())
	t.Setenv("WORKBENCH_ENV_FILE", filepath.Join(t.TempDir(), "missing"))
	t.Setenv("WORKBENCH_MCP_TOKEN", "abc")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workbench.MCPToken != "abc" {
		t.Fatalf("mcp token = %q", cfg.Workbench.MCPToken)
	}
}

func TestGenerateToken(t *testing.T) {
	a, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	b, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != 64 || len(b) != 64 || a == b {
		t.Fatalf("tokens = %q %q", a, b)
	}
}

func TestWorkspaceOpenCodeConfigHasMCP(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "workspace", "opencode.json"))
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		MCP struct {
			Servers map[string]struct {
				Type        string            `json:"type"`
				Command     []string          `json:"command"`
				Environment map[string]string `json:"environment"`
			} `json:"servers"`
		} `json:"mcp"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid workspace/opencode.json: %v", err)
	}
	srv, ok := parsed.MCP.Servers["workbench"]
	if !ok {
		t.Fatalf("workbench MCP server missing: %s", raw)
	}
	if srv.Type != "local" {
		t.Fatalf("type = %q", srv.Type)
	}
	if len(srv.Command) < 2 || !strings.Contains(strings.Join(srv.Command, " "), "mcp-serve") {
		t.Fatalf("command = %v", srv.Command)
	}
	if srv.Environment["WORKBENCH_MCP_TOKEN"] != "{env:WORKBENCH_MCP_TOKEN}" {
		t.Fatalf("environment = %v", srv.Environment)
	}
}
