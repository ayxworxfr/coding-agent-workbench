package feishu

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

func TestCardWithApproval(t *testing.T) {
	raw, err := cardJSON(domain.Outbound{
		Text:     "需要执行命令",
		Approval: &domain.ApprovalPrompt{ID: "abc123", Tool: "bash", Summary: "rm -rf build"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var card map[string]any
	if err := json.Unmarshal([]byte(raw), &card); err != nil {
		t.Fatalf("card is not JSON: %v", err)
	}
	if card["schema"] != "2.0" {
		t.Fatalf("schema = %v", card["schema"])
	}
	if !strings.Contains(raw, `"a":"abc123"`) || !strings.Contains(raw, `"d":"reject"`) {
		t.Fatalf("callback values missing: %s", raw)
	}
	if !strings.Contains(raw, "允许一次") || !strings.Contains(raw, "拒绝") {
		t.Fatalf("buttons missing: %s", raw)
	}
}

func TestCardWithoutApproval(t *testing.T) {
	raw, err := cardJSON(domain.Outbound{Text: "完成"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "behaviors") {
		t.Fatalf("plain card has buttons: %s", raw)
	}
}

func TestTruncateUTF8(t *testing.T) {
	got := truncateUTF8("你好世界", 7)
	if got != "你好…" {
		t.Fatalf("truncate = %q", got)
	}
}
