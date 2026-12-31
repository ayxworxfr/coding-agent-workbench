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

func TestCardWithForm(t *testing.T) {
	raw, err := cardJSON(domain.Outbound{
		Title: "❓ Web Search",
		Tone:  domain.ToneWarning,
		Form: &domain.FormPrompt{
			ID:            "abc123",
			SubmitAllowed: true,
			Fields: []domain.FormFieldView{{
				Title: "Web Search", Description: "Allow OpenCode to search the web?",
				Options: []domain.FormOptionView{
					{Label: "Allow search"},
					{Label: "Disable web search", Selected: true},
				},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var card map[string]any
	if err := json.Unmarshal([]byte(raw), &card); err != nil {
		t.Fatalf("card is not JSON: %v", err)
	}
	for _, want := range []string{
		`"f":"abc123"`, `"fi":"0"`, `"oi":"1"`, `"act":"submit"`, `"act":"cancel"`,
		"✅ Disable web search", "提交", "取消",
	} {
		if !strings.Contains(raw, want) {
			t.Fatalf("card missing %q: %s", want, raw)
		}
	}
	if strings.Index(raw, `"act":"cancel"`) > strings.Index(raw, `"act":"submit"`) {
		t.Fatalf("cancel should appear before submit: %s", raw)
	}
}

func TestCardFormSingleFieldHasNoSubmit(t *testing.T) {
	raw, err := cardJSON(domain.Outbound{
		Title: "❓ Web Search",
		Form: &domain.FormPrompt{
			ID: "abc123",
			Fields: []domain.FormFieldView{{
				Title:   "Web Search",
				Options: []domain.FormOptionView{{Label: "Allow"}, {Label: "Disable"}},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, `"act":"submit"`) {
		t.Fatalf("single-field form has a submit button: %s", raw)
	}
}

func TestCardWithMultiselectForm(t *testing.T) {
	raw, err := cardJSON(domain.Outbound{
		Title: "❓ Questions",
		Form: &domain.FormPrompt{
			ID:            "abc123",
			SubmitAllowed: true,
			Fields: []domain.FormFieldView{{
				Title:    "回复风格",
				Multiple: true,
				Options: []domain.FormOptionView{
					{Label: "简洁", Selected: true},
					{Label: "详细"},
				},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"（可多选）", "✅ 简洁", `"act":"submit"`, `"f":"abc123"`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("card missing %q: %s", want, raw)
		}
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

func TestCardSections(t *testing.T) {
	raw, err := cardJSON(domain.Outbound{
		Title:     "✅ 已完成",
		Tone:      domain.ToneSuccess,
		Text:      "# 结果\n\n---\n\n正文",
		Tools:     []domain.ToolView{{Label: "运行命令", Summary: "go test ./...", Status: domain.ToolDone}},
		ToolCount: 1,
		Footer:    "用时 2s",
		Final:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var card map[string]any
	if err := json.Unmarshal([]byte(raw), &card); err != nil {
		t.Fatalf("card is not JSON: %v", err)
	}
	header, ok := card["header"].(map[string]any)
	if !ok || header["template"] != "green" {
		t.Fatalf("header = %+v", card["header"])
	}
	title, _ := header["title"].(map[string]any)
	if title["content"] != "✅ 已完成" {
		t.Fatalf("title = %+v", title)
	}
	body := card["body"].(map[string]any)
	elements := body["elements"].([]any)
	var markdown []string
	var note string
	for _, item := range elements {
		element := item.(map[string]any)
		if content, ok := element["content"].(string); ok {
			markdown = append(markdown, content)
		}
		if element["tag"] == "div" {
			if text, ok := element["text"].(map[string]any); ok {
				note, _ = text["content"].(string)
			}
		}
	}
	joined := strings.Join(markdown, "\n")
	if !strings.Contains(joined, "# 结果") || !strings.Contains(joined, "<hr>") {
		t.Fatalf("answer markdown = %q", joined)
	}
	if !strings.Contains(joined, "工具调用") || !strings.Contains(joined, "✅ **运行命令** `go test ./...`") {
		t.Fatalf("tool section = %q", joined)
	}
	if !strings.Contains(note, "用时 2s") {
		t.Fatalf("footer = %q", note)
	}
	if strings.Contains(raw, "behaviors") {
		t.Fatalf("card without approval has buttons: %s", raw)
	}
}

func TestCardTruncatesToByteBudget(t *testing.T) {
	huge := strings.Repeat("\n\"", 8000)
	raw, err := cardJSON(domain.Outbound{
		Title: "✅ 已完成", Tone: domain.ToneSuccess, Text: huge, Final: true, Markdown: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > maxCardBytes {
		t.Fatalf("card size = %d, want <= %d", len(raw), maxCardBytes)
	}
	if !strings.Contains(raw, "已完成") {
		t.Fatal("truncated card lost the status title")
	}
	if !json.Valid([]byte(raw)) {
		t.Fatal("truncated card is not valid JSON")
	}
}

func TestTruncateUTF8(t *testing.T) {
	got := truncateUTF8("你好世界", 7)
	if got != "你好…" {
		t.Fatalf("truncate = %q", got)
	}
}
