package telegram

import (
	"strings"
	"testing"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

func TestParseCallback(t *testing.T) {
	id, decision, ok := parseCallback("ap:abc123:once")
	if !ok || id != "abc123" || decision != domain.DecisionOnce {
		t.Fatalf("parse = %q %q %v", id, decision, ok)
	}
	for _, bad := range []string{"", "ap:abc", "xx:abc:once", "ap::once", "ap:abc:maybe"} {
		if _, _, ok := parseCallback(bad); ok {
			t.Fatalf("%q should be invalid", bad)
		}
	}
}

func TestRedactSecret(t *testing.T) {
	token := "123456:ABC-DEF"
	message := `Post "https://api.telegram.org/bot` + token + `/getMe": EOF`
	got := redactSecret(message, token)
	if strings.Contains(got, token) {
		t.Fatalf("token was not redacted: %q", got)
	}
	if !strings.Contains(got, "<telegram-token>") {
		t.Fatalf("redaction marker missing: %q", got)
	}
}

func TestParseFormCallback(t *testing.T) {
	choice, ok := parseFormCallback("fq:abc123:0:1")
	if !ok || choice.FormID != "abc123" || choice.FieldIndex != 0 || choice.OptionIndex != 1 || choice.Action != domain.FormChoose {
		t.Fatalf("choose = %+v ok=%v", choice, ok)
	}
	choice, ok = parseFormCallback("fq:abc123:submit")
	if !ok || choice.Action != domain.FormSubmit {
		t.Fatalf("submit = %+v ok=%v", choice, ok)
	}
	choice, ok = parseFormCallback("fq:abc123:cancel")
	if !ok || choice.Action != domain.FormCancel {
		t.Fatalf("cancel = %+v ok=%v", choice, ok)
	}
	for _, bad := range []string{"", "fq:", "fq::0:1", "fq:abc:1", "fq:abc:0", "fq:abc:0:x", "xx:abc:0:1"} {
		if _, ok := parseFormCallback(bad); ok {
			t.Fatalf("%q should be invalid", bad)
		}
	}
}

func TestFormKeyboard(t *testing.T) {
	kb := formKeyboard(domain.FormPrompt{
		ID:            "abc123",
		SubmitAllowed: true,
		Fields: []domain.FormFieldView{{
			Options: []domain.FormOptionView{
				{Label: "Allow search"},
				{Label: "Disable web search", Selected: true},
			},
		}},
	})
	if len(kb.InlineKeyboard) != 4 {
		t.Fatalf("rows = %d", len(kb.InlineKeyboard))
	}
	if data := kb.InlineKeyboard[0][0].CallbackData; data == nil || *data != "fq:abc123:0:0" {
		t.Fatalf("first callback = %v", data)
	}
	if text := kb.InlineKeyboard[1][0].Text; !strings.HasPrefix(text, "✅ ") {
		t.Fatalf("selected label = %q", text)
	}
	if data := kb.InlineKeyboard[2][0].CallbackData; data == nil || *data != "fq:abc123:submit" {
		t.Fatalf("submit callback = %v", data)
	}
	if data := kb.InlineKeyboard[3][0].CallbackData; data == nil || *data != "fq:abc123:cancel" {
		t.Fatalf("cancel callback = %v", data)
	}
	for _, row := range kb.InlineKeyboard {
		for _, button := range row {
			if button.CallbackData != nil && len(*button.CallbackData) > 64 {
				t.Fatalf("callback data too long: %q", *button.CallbackData)
			}
		}
	}
}

func TestFormKeyboardNumbersMultiFieldOptions(t *testing.T) {
	kb := formKeyboard(domain.FormPrompt{
		ID:            "abc123",
		SubmitAllowed: true,
		Fields: []domain.FormFieldView{
			{Title: "下一步意图", Options: []domain.FormOptionView{{Label: "测试表单"}}},
			{Title: "回复风格", Multiple: true, Options: []domain.FormOptionView{{Label: "简洁", Selected: true}}},
		},
	})
	if len(kb.InlineKeyboard) != 4 {
		t.Fatalf("rows = %d", len(kb.InlineKeyboard))
	}
	if got := kb.InlineKeyboard[0][0].Text; got != "1. 测试表单" {
		t.Fatalf("first field option = %q", got)
	}
	if got := kb.InlineKeyboard[1][0].Text; got != "✅ 2. 简洁" {
		t.Fatalf("second field option = %q", got)
	}
	if data := kb.InlineKeyboard[1][0].CallbackData; data == nil || *data != "fq:abc123:1:0" {
		t.Fatalf("second field callback = %v", data)
	}
}

func TestApprovalKeyboard(t *testing.T) {
	kb := approvalKeyboard("abc")
	if len(kb.InlineKeyboard) != 2 || len(kb.InlineKeyboard[0]) != 2 || len(kb.InlineKeyboard[1]) != 1 {
		t.Fatalf("keyboard = %+v", kb)
	}
	if data := kb.InlineKeyboard[0][0].CallbackData; data == nil || *data != "ap:abc:once" {
		t.Fatalf("callback = %v", data)
	}
	if data := kb.InlineKeyboard[1][0].CallbackData; data == nil || *data != "ap:abc:always" {
		t.Fatalf("callback = %v", data)
	}
}
