package opencode

import (
	"testing"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
)

func TestNormalizeTextDelta(t *testing.T) {
	raw := []byte(`{"directory":"/w","payload":{"id":"evt_1","type":"session.next.text.delta","properties":{"sessionID":"ses_1","assistantMessageID":"msg_1","textID":"txt_1","delta":"hello"}}}`)
	ev, ok := normalizeEvent(raw)
	if !ok {
		t.Fatal("event was dropped")
	}
	if ev.Type != agent.EventTextDelta || ev.SessionID != "ses_1" || ev.Delta != "hello" {
		t.Fatalf("unexpected event: %+v", ev)
	}
}

func TestNormalizeTextPart(t *testing.T) {
	raw := []byte(`{"payload":{"id":"evt_2","type":"message.part.updated","properties":{"sessionID":"ses_1","part":{"type":"text","messageID":"msg_1","text":"full text"}}}}`)
	ev, ok := normalizeEvent(raw)
	if !ok || ev.Type != agent.EventText || ev.Text != "full text" {
		t.Fatalf("unexpected event: %+v ok=%v", ev, ok)
	}
}

func TestNormalizeLegacyPermission(t *testing.T) {
	raw := []byte(`{"payload":{"id":"evt_3","type":"permission.asked","properties":{"id":"per_1","sessionID":"ses_1","permission":"bash","patterns":["rm -rf build"],"metadata":{"command":"rm -rf build"},"always":["bash"]}}}`)
	ev, ok := normalizeEvent(raw)
	if !ok || ev.Type != agent.EventPermission || ev.Permission == nil {
		t.Fatalf("unexpected event: %+v ok=%v", ev, ok)
	}
	p := ev.Permission
	if p.ID != "per_1" || p.SessionID != "ses_1" || p.Tool != "bash" || p.V2 {
		t.Fatalf("unexpected permission: %+v", p)
	}
	if p.Summary == "" {
		t.Fatal("permission summary is empty")
	}
}

func TestNormalizeV2Permission(t *testing.T) {
	raw := []byte(`{"payload":{"id":"evt_4","type":"permission.v2.asked","properties":{"id":"per_2","sessionID":"ses_1","action":"edit","resources":["/w/a.go"],"save":[]}}}`)
	ev, ok := normalizeEvent(raw)
	if !ok || ev.Type != agent.EventPermission || ev.Permission == nil {
		t.Fatalf("unexpected event: %+v ok=%v", ev, ok)
	}
	if !ev.Permission.V2 || ev.Permission.Tool != "edit" {
		t.Fatalf("unexpected permission: %+v", ev.Permission)
	}
}

func TestNormalizeToolAndIdle(t *testing.T) {
	tool := []byte(`{"payload":{"id":"evt_5","type":"session.next.tool.called","properties":{"sessionID":"ses_1","assistantMessageID":"msg_1","callID":"call_1","tool":"bash","input":{"command":"ls"},"provider":{"executed":true}}}}`)
	ev, ok := normalizeEvent(tool)
	if !ok || ev.Type != agent.EventToolCalled || ev.Tool != "bash" || ev.ToolCallID != "call_1" {
		t.Fatalf("unexpected tool event: %+v ok=%v", ev, ok)
	}
	idle := []byte(`{"payload":{"id":"evt_6","type":"session.idle","properties":{"sessionID":"ses_1"}}}`)
	ev, ok = normalizeEvent(idle)
	if !ok || ev.Type != agent.EventIdle || ev.SessionID != "ses_1" {
		t.Fatalf("unexpected idle event: %+v ok=%v", ev, ok)
	}
}
