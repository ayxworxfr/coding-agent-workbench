package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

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
	if cfg.Agent.BaseURL != "http://127.0.0.1:4096" {
		t.Fatalf("agent base = %q", cfg.Agent.BaseURL)
	}
	if !cfg.Feishu.RequireMention {
		t.Fatal("FEISHU_REQUIRE_MENTION should default to true")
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
