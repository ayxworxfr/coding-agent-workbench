package service

import (
	"strings"
	"testing"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

func TestApplyTokenUsageFallsBackToEventContextLimit(t *testing.T) {
	svc := &Service{}
	sess := &sessionState{}
	svc.applyTokenUsage(sess, agent.Event{
		Type:         agent.EventStepUsage,
		Model:        agent.ModelRef{ProviderID: "anthropic", ID: "claude-sonnet-4-5"},
		Tokens:       agent.TokenUsage{Input: 1000, Output: 100},
		ContextLimit: 200_000,
	})
	if sess.modelName != "claude-sonnet-4-5" || sess.contextMax != 200_000 {
		t.Fatalf("model=%q contextMax=%d", sess.modelName, sess.contextMax)
	}
	stats := usageStatsFor(sess, nil)
	if got, _ := buildTitle("done", stats); !strings.Contains(got, "claude-sonnet-4-5") || !strings.Contains(got, "<1%") {
		t.Fatalf("title = %q", got)
	}
}

func TestBuildTitleWithStats(t *testing.T) {
	stats := usageStats{
		modelName:    "DeepSeek Flash",
		contextUsed:  18800,
		contextMax:   1_000_000,
		sessionCost:  0.024,
		sessionKnown: true,
	}
	title, tone := buildTitle("done", stats)
	if title != "✅ DeepSeek Flash · 2% · 会话 $0.024" {
		t.Fatalf("done title = %q", title)
	}
	if tone != domain.ToneSuccess {
		t.Fatalf("done tone = %q", tone)
	}
	title, _ = buildTitle("running", stats)
	if title != "⏳ DeepSeek Flash · 2% · 会话 $0.024" {
		t.Fatalf("running title = %q", title)
	}
	title, _ = buildTitle("error", stats)
	if !strings.HasPrefix(title, "❌ 执行失败 · DeepSeek Flash") {
		t.Fatalf("error title = %q", title)
	}
}

func TestBuildTitleFallsBackWithoutStats(t *testing.T) {
	cases := map[string]string{
		"running": "⏳ 执行中",
		"done":    "✅ 已完成",
		"error":   "❌ 执行失败",
		"timeout": "⌛ 执行超时",
		"aborted": "⛔ 已停止",
	}
	for status, want := range cases {
		if got, _ := buildTitle(status, usageStats{}); got != want {
			t.Fatalf("buildTitle(%q) = %q, want %q", status, got, want)
		}
	}
}

func TestBuildTitleOmitsUnknownContext(t *testing.T) {
	stats := usageStats{modelName: "DeepSeek Flash", sessionCost: 0.001, sessionKnown: true}
	if got, _ := buildTitle("done", stats); got != "✅ DeepSeek Flash · 会话 $0.001" {
		t.Fatalf("title = %q", got)
	}
}

func TestBuildTitleUsesSubOnePercent(t *testing.T) {
	stats := usageStats{modelName: "DeepSeek Flash", contextUsed: 4000, contextMax: 1_000_000}
	if got, _ := buildTitle("done", stats); got != "✅ DeepSeek Flash · <1%" {
		t.Fatalf("title = %q", got)
	}
}

func TestBuildTitleFreeModel(t *testing.T) {
	stats := usageStats{modelName: "SubQ Savant", free: true, sessionKnown: true}
	if got, _ := buildTitle("done", stats); got != "✅ SubQ Savant · 会话 免费" {
		t.Fatalf("title = %q", got)
	}
}

func TestBuildFooter(t *testing.T) {
	run := &runState{status: "running", started: time.Now()}
	stats := usageStats{
		contextUsed: 18800, contextMax: 1_000_000,
		cacheRate: 89, cacheKnown: true,
		runCost: 0.003, runKnown: true,
	}
	got := buildFooter(run, stats)
	want := "上下文 18.8K/1M · 缓存 89% · 本轮 $0.003"
	if got != want {
		t.Fatalf("footer = %q, want %q", got, want)
	}

	run.final = true
	run.started = time.Now().Add(-2 * time.Second)
	got = buildFooter(run, stats)
	if !strings.HasSuffix(got, " · 用时 2s") {
		t.Fatalf("final footer = %q", got)
	}
}

func TestBuildFooterFreeRun(t *testing.T) {
	run := &runState{status: "running", started: time.Now()}
	stats := usageStats{runCost: 0, runKnown: true, free: true}
	if got := buildFooter(run, stats); got != "本轮 免费" {
		t.Fatalf("footer = %q", got)
	}
}

func TestFormatUSD(t *testing.T) {
	cases := map[float64]string{
		0:        "$0.000",
		0.0004:   "<$0.001",
		0.0005:   "$0.001",
		0.024:    "$0.024",
		1.5:      "$1.50",
		-0.00001: "$0.000",
	}
	for in, want := range cases {
		if got := formatUSD(in); got != want {
			t.Fatalf("formatUSD(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestFormatTokens(t *testing.T) {
	cases := map[int64]string{
		999:     "999",
		1500:    "1.5K",
		18800:   "18.8K",
		19000:   "19K",
		999499:  "999.5K",
		999500:  "1M",
		1048576: "1M",
		1200000: "1.2M",
	}
	for in, want := range cases {
		if got := formatTokens(in); got != want {
			t.Fatalf("formatTokens(%d) = %q, want %q", in, got, want)
		}
	}
}
