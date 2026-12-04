package telegram

import (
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
