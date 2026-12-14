package service

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent/claudecode"
	"github.com/ayxworxfr/coding-agent-workbench/internal/agent/opencode"
	"github.com/ayxworxfr/coding-agent-workbench/internal/config"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
	"github.com/ayxworxfr/coding-agent-workbench/internal/store"
)

// TestOpenCodeEndToEnd is opt-in because it calls a real model. Run with:
//
//	OPENCODE_E2E=1 OPENCODE_BASE_URL=http://127.0.0.1:4096 \
//	OPENCODE_PASSWORD=... OPENCODE_MODEL=deepseek/deepseek-flash \
//	go test ./internal/service -run TestOpenCodeEndToEnd -v
func TestOpenCodeEndToEnd(t *testing.T) {
	if os.Getenv("OPENCODE_E2E") == "" {
		t.Skip("set OPENCODE_E2E=1 to run against a real OpenCode kernel")
	}
	baseURL := envOr("OPENCODE_BASE_URL", "http://127.0.0.1:4096")
	password := envOr("OPENCODE_PASSWORD", os.Getenv("OPENCODE_SERVER_PASSWORD"))
	model := os.Getenv("OPENCODE_MODEL")
	workdir := envOr("OPENCODE_WORKDIR", t.TempDir())

	st, err := store.Open(filepath.Join(t.TempDir(), "e2e.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ag := opencode.New(opencode.Config{
		BaseURL: baseURL, Username: os.Getenv("OPENCODE_USERNAME"), Password: password,
		Provider: "deepseek", Model: model, RequestTimeout: 30 * time.Second,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	cfg := config.Config{
		Workbench: config.Workbench{
			Workdir: workdir, StreamInterval: 200 * time.Millisecond,
			ApprovalTimeout: 10 * time.Second, RunTimeout: 2 * time.Minute,
		},
		Feishu: config.Feishu{AllowedOpenIDs: []string{"ou_1"}},
		Agent: config.Agent{
			Backend:        config.BackendOpenCode,
			StartupTimeout: 20 * time.Second,
			OpenCode: config.OpenCode{
				BaseURL: baseURL, Provider: "deepseek", Model: model, RequestTimeout: 30 * time.Second,
			},
		},
	}
	ch := &fakeChannel{}
	svc := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), st, ag, ch)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if err := svc.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer svc.Close()

	if err := svc.Handle(ctx, inbound("Reply with exactly: OK")); err != nil {
		t.Fatalf("handle: %v", err)
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		out := ch.lastUpdatedMsg()
		if out.Final {
			t.Logf("final title=%q footer=%q", out.Title, out.Footer)
			if !strings.Contains(strings.ToLower(out.Title), "deepseek") {
				t.Fatalf("final title is missing the model: %q", out.Title)
			}
			if !strings.Contains(out.Footer, "上下文") || !strings.Contains(out.Footer, "本轮") {
				t.Fatalf("final footer is missing usage: %q", out.Footer)
			}
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("run did not finish; last update: %q", ch.lastUpdated())
}

// TestClaudeCodeEndToEnd is opt-in because it calls the real Claude Code CLI
// and a model. Run with:
//
//	CLAUDE_E2E=1 go test ./internal/service -run TestClaudeCodeEndToEnd -v
func TestClaudeCodeEndToEnd(t *testing.T) {
	if os.Getenv("CLAUDE_E2E") == "" {
		t.Skip("set CLAUDE_E2E=1 to run against the real Claude Code CLI")
	}
	binary := envOr("CLAUDE_BIN", "claude")
	model := os.Getenv("CLAUDE_MODEL")
	workdir := envOr("CLAUDE_E2E_WORKDIR", t.TempDir())

	st, err := store.Open(filepath.Join(t.TempDir(), "claude-e2e.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ag := claudecode.New(claudecode.Config{
		Binary: binary, Model: model, PermissionMode: "acceptEdits",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	cfg := config.Config{
		Workbench: config.Workbench{
			Workdir: workdir, StreamInterval: 200 * time.Millisecond,
			ApprovalTimeout: 10 * time.Second, RunTimeout: 2 * time.Minute,
		},
		Feishu: config.Feishu{AllowedOpenIDs: []string{"ou_1"}},
		Agent:  config.Agent{Backend: config.BackendClaudeCode, StartupTimeout: 20 * time.Second},
	}
	ch := &fakeChannel{}
	svc := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), st, ag, ch)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if err := svc.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer svc.Close()

	if err := svc.Handle(ctx, inbound("Reply with exactly: OK")); err != nil {
		t.Fatalf("handle first prompt: %v", err)
	}
	first := waitFinalCount(t, ch, 1, 60*time.Second)
	t.Logf("first final: title=%q footer=%q text=%q", first.Title, first.Footer, first.Text)
	if !strings.HasPrefix(first.Title, "✅") || first.Title == "✅ 已完成" {
		t.Fatalf("title is missing usage stats: %q", first.Title)
	}
	if !strings.Contains(first.Footer, "上下文") || !strings.Contains(first.Footer, "本轮") {
		t.Fatalf("footer is missing usage: %q", first.Footer)
	}
	if !strings.Contains(strings.ToLower(first.Text), "ok") {
		t.Fatalf("first answer = %q", first.Text)
	}

	if err := svc.Handle(ctx, inbound("Use the Write tool to create e2e.txt in the current directory with content hi, then reply done.")); err != nil {
		t.Fatalf("handle second prompt: %v", err)
	}
	second := waitFinalCount(t, ch, 2, 90*time.Second)
	t.Logf("second final: title=%q footer=%q text=%q", second.Title, second.Footer, second.Text)
	if !strings.HasPrefix(second.Title, "✅") {
		t.Fatalf("second turn did not finish cleanly: %q %q", second.Title, second.Text)
	}
	data, err := os.ReadFile(filepath.Join(workdir, "e2e.txt"))
	if err != nil || strings.TrimSpace(string(data)) != "hi" {
		t.Fatalf("e2e.txt = %q err=%v", data, err)
	}
}

func waitFinalCount(t *testing.T, ch *fakeChannel, want int, timeout time.Duration) domain.Outbound {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ch.mu.Lock()
		count := 0
		var last domain.Outbound
		for _, msg := range ch.updated {
			if msg.Final {
				count++
				last = msg
			}
		}
		ch.mu.Unlock()
		if count >= want {
			return last
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("run did not produce final update #%d; last update: %q", want, ch.lastUpdated())
	return domain.Outbound{}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
