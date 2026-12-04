package opencode

import "testing"

func TestNormalizeV2ConnectedIsDropped(t *testing.T) {
	raw := []byte(`{"id":"evt_1","type":"server.connected","data":{"stream":"x"}}`)
	if _, ok := normalizeEvent(raw); ok {
		t.Fatal("server.connected should be replaced by streamOnce's synthetic event")
	}
}

func TestNormalizeV2Text(t *testing.T) {
	raw := []byte(`{"id":"evt_2","type":"session.text.delta","data":{"sessionID":"ses_1","assistantMessageID":"msg_1","ordinal":0,"delta":"OK"}}`)
	ev, ok := normalizeEvent(raw)
	if !ok || ev.Type != EventTextDelta || ev.Delta != "OK" || ev.SessionID != "ses_1" {
		t.Fatalf("unexpected event: %+v ok=%v", ev, ok)
	}
}

func TestNormalizeV2Tool(t *testing.T) {
	started := []byte(`{"id":"evt_3","type":"session.tool.input.started","data":{"sessionID":"ses_1","assistantMessageID":"msg_1","id":"call_1","name":"shell"}}`)
	ev, ok := normalizeEvent(started)
	if !ok || ev.Type != EventToolCalled || ev.Tool != "shell" || ev.ToolCallID != "call_1" {
		t.Fatalf("unexpected started event: %+v ok=%v", ev, ok)
	}
	called := []byte(`{"id":"evt_4","type":"session.tool.called","data":{"sessionID":"ses_1","assistantMessageID":"msg_1","id":"call_1","input":{"command":"echo hi"},"executed":false}}`)
	ev, ok = normalizeEvent(called)
	if !ok || ev.Type != EventToolCalled || ev.ToolCallID != "call_1" || ev.Text == "" {
		t.Fatalf("unexpected called event: %+v ok=%v", ev, ok)
	}
	success := []byte(`{"id":"evt_5","type":"session.tool.success","data":{"sessionID":"ses_1","assistantMessageID":"msg_1","id":"call_1","content":[{"type":"text","text":"hi\n"}],"executed":false}}`)
	ev, ok = normalizeEvent(success)
	if !ok || ev.Type != EventToolSuccess || ev.Text != "hi\n" {
		t.Fatalf("unexpected success event: %+v ok=%v", ev, ok)
	}
}

func TestNormalizeV2PermissionAndExecution(t *testing.T) {
	perm := []byte(`{"id":"evt_6","type":"permission.asked","data":{"id":"per_1","sessionID":"ses_1","action":"read","resources":[".env"],"message":"read .env"}}`)
	ev, ok := normalizeEvent(perm)
	if !ok || ev.Type != EventPermission || ev.Permission == nil {
		t.Fatalf("unexpected permission event: %+v ok=%v", ev, ok)
	}
	if !ev.Permission.V2 || ev.Permission.Tool != "read" || len(ev.Permission.Patterns) != 1 {
		t.Fatalf("unexpected permission: %+v", ev.Permission)
	}
	done := []byte(`{"id":"evt_7","type":"session.execution.succeeded","data":{"sessionID":"ses_1"}}`)
	ev, ok = normalizeEvent(done)
	if !ok || ev.Type != EventIdle || ev.SessionID != "ses_1" {
		t.Fatalf("unexpected execution event: %+v ok=%v", ev, ok)
	}
}

func TestNormalizeV2Form(t *testing.T) {
	raw := []byte(`{"id":"evt_9","type":"form.created","data":{"form":{"id":"form_1","sessionID":"ses_1","title":"Pick one","fields":[{"name":"choice"}]}}}`)
	ev, ok := normalizeEvent(raw)
	if !ok || ev.Type != EventQuestion || ev.ID != "form_1" || ev.SessionID != "ses_1" {
		t.Fatalf("unexpected event: %+v ok=%v", ev, ok)
	}
	if ev.Text == "" {
		t.Fatal("form text is empty")
	}
}

func TestNormalizeV2Interrupted(t *testing.T) {
	raw := []byte(`{"id":"evt_8","type":"session.execution.interrupted","data":{"sessionID":"ses_1","reason":"user"}}`)
	ev, ok := normalizeEvent(raw)
	if !ok || ev.Type != EventInterrupted || ev.Status != "user" {
		t.Fatalf("unexpected event: %+v ok=%v", ev, ok)
	}
}
