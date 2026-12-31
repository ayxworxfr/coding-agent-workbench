package opencode

import (
	"testing"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
)

func TestNormalizeV2ConnectedIsDropped(t *testing.T) {
	raw := []byte(`{"id":"evt_1","type":"server.connected","data":{"stream":"x"}}`)
	if _, ok := normalizeEvent(raw); ok {
		t.Fatal("server.connected should be replaced by streamOnce's synthetic event")
	}
}

func TestNormalizeV2Text(t *testing.T) {
	raw := []byte(`{"id":"evt_2","type":"session.text.delta","data":{"sessionID":"ses_1","assistantMessageID":"msg_1","ordinal":0,"delta":"OK"}}`)
	ev, ok := normalizeEvent(raw)
	if !ok || ev.Type != agent.EventTextDelta || ev.Delta != "OK" || ev.SessionID != "ses_1" {
		t.Fatalf("unexpected event: %+v ok=%v", ev, ok)
	}
	if ev.AssistantMessageID != "msg_1" || ev.TextID != "text:0" {
		t.Fatalf("text identity = %q/%q", ev.AssistantMessageID, ev.TextID)
	}
	ended := []byte(`{"id":"evt_2b","type":"session.text.ended","data":{"sessionID":"ses_1","assistantMessageID":"msg_1","ordinal":1,"text":"done"}}`)
	ev, ok = normalizeEvent(ended)
	if !ok || ev.Type != agent.EventText || ev.Text != "done" || ev.TextID != "text:1" {
		t.Fatalf("unexpected ended event: %+v ok=%v", ev, ok)
	}
}

func TestNormalizeV2Tool(t *testing.T) {
	started := []byte(`{"id":"evt_3","type":"session.tool.input.started","data":{"sessionID":"ses_1","assistantMessageID":"msg_1","id":"call_1","name":"shell"}}`)
	ev, ok := normalizeEvent(started)
	if !ok || ev.Type != agent.EventToolCalled || ev.Tool != "shell" || ev.ToolCallID != "call_1" {
		t.Fatalf("unexpected started event: %+v ok=%v", ev, ok)
	}
	called := []byte(`{"id":"evt_4","type":"session.tool.called","data":{"sessionID":"ses_1","assistantMessageID":"msg_1","id":"call_1","input":{"command":"echo hi"},"executed":false}}`)
	ev, ok = normalizeEvent(called)
	if !ok || ev.Type != agent.EventToolCalled || ev.ToolCallID != "call_1" || ev.Text == "" {
		t.Fatalf("unexpected called event: %+v ok=%v", ev, ok)
	}
	success := []byte(`{"id":"evt_5","type":"session.tool.success","data":{"sessionID":"ses_1","assistantMessageID":"msg_1","id":"call_1","content":[{"type":"text","text":"hi\n"}],"executed":false}}`)
	ev, ok = normalizeEvent(success)
	if !ok || ev.Type != agent.EventToolSuccess || ev.Text != "hi\n" {
		t.Fatalf("unexpected success event: %+v ok=%v", ev, ok)
	}
}

func TestNormalizeV2PermissionAndExecution(t *testing.T) {
	perm := []byte(`{"id":"evt_6","type":"permission.asked","data":{"id":"per_1","sessionID":"ses_1","action":"read","resources":[".env"],"message":"read .env"}}`)
	ev, ok := normalizeEvent(perm)
	if !ok || ev.Type != agent.EventPermission || ev.Permission == nil {
		t.Fatalf("unexpected permission event: %+v ok=%v", ev, ok)
	}
	if !ev.Permission.V2 || ev.Permission.Tool != "read" || len(ev.Permission.Patterns) != 1 {
		t.Fatalf("unexpected permission: %+v", ev.Permission)
	}
	done := []byte(`{"id":"evt_7","type":"session.execution.succeeded","data":{"sessionID":"ses_1"}}`)
	ev, ok = normalizeEvent(done)
	if !ok || ev.Type != agent.EventIdle || ev.SessionID != "ses_1" {
		t.Fatalf("unexpected execution event: %+v ok=%v", ev, ok)
	}
}

func TestNormalizeV2Compaction(t *testing.T) {
	started := []byte(`{"id":"evt_c1","type":"session.compaction.started","data":{"sessionID":"ses_1","reason":"manual","inputID":"msg_1"}}`)
	ev, ok := normalizeEvent(started)
	if !ok || ev.Type != agent.EventCompactionStarted || ev.SessionID != "ses_1" || ev.Status != "manual" {
		t.Fatalf("unexpected started event: %+v ok=%v", ev, ok)
	}
	ended := []byte(`{"id":"evt_c2","type":"session.compaction.ended","data":{"sessionID":"ses_1","reason":"manual","cost":0.0001,"tokens":{"input":10,"output":2,"reasoning":0,"cache":{"read":3,"write":0}}}}`)
	ev, ok = normalizeEvent(ended)
	if !ok || ev.Type != agent.EventCompactionEnded || ev.SessionID != "ses_1" || ev.Cost != 0.0001 || ev.Tokens.Input != 10 || ev.Tokens.Cache.Read != 3 {
		t.Fatalf("unexpected ended event: %+v ok=%v", ev, ok)
	}
	failed := []byte(`{"id":"evt_c3","type":"session.compaction.failed","data":{"sessionID":"ses_1","reason":"manual","error":{"type":"compaction.unavailable","message":"Nothing to compact yet"}}}`)
	ev, ok = normalizeEvent(failed)
	if !ok || ev.Type != agent.EventCompactionFailed || ev.Error != "Nothing to compact yet" {
		t.Fatalf("unexpected failed event: %+v ok=%v", ev, ok)
	}
	done := []byte(`{"id":"evt_c4","type":"session.execution.succeeded","data":{"sessionID":"ses_1"}}`)
	ev, ok = normalizeEvent(done)
	if !ok || ev.Type != agent.EventIdle || ev.Status != "execution.succeeded" {
		t.Fatalf("execution idle marker = %+v ok=%v", ev, ok)
	}
}

func TestNormalizeV2Form(t *testing.T) {
	raw := []byte(`{"id":"evt_9","type":"form.created","data":{"form":{"id":"frm_1","sessionID":"ses_1","title":"Web Search","metadata":{"kind":"websearch.provider"},"fields":[{"key":"choice","description":"Allow OpenCode to search the web?","type":"string","required":true,"custom":false,"options":[{"value":"allow","label":"Allow"},{"value":"disable","label":"Disable"}]}]}}}`)
	ev, ok := normalizeEvent(raw)
	if !ok || ev.Type != agent.EventQuestion || ev.ID != "frm_1" || ev.SessionID != "ses_1" {
		t.Fatalf("unexpected event: %+v ok=%v", ev, ok)
	}
	if ev.Text == "" {
		t.Fatal("form text is empty")
	}
	if ev.Form == nil || ev.Form.ID != "frm_1" || ev.Form.Title != "Web Search" || len(ev.Form.Fields) != 1 {
		t.Fatalf("form = %+v", ev.Form)
	}
	field := ev.Form.Fields[0]
	if field.Key != "choice" || field.Type != "string" || !field.Required || len(field.Options) != 2 {
		t.Fatalf("field = %+v", field)
	}
	if field.Options[1].Value != "disable" || field.Options[1].Label != "Disable" {
		t.Fatalf("options = %+v", field.Options)
	}
}

func TestNormalizeV2MultiselectForm(t *testing.T) {
	raw := []byte(`{"id":"evt_11","type":"form.created","data":{"form":{"id":"frm_3","sessionID":"ses_1","title":"Questions","fields":[{"key":"q0","title":"下一步意图","type":"string","required":true,"custom":true,"options":[{"value":"test","label":"测试"}]},{"key":"q1","title":"回复风格","type":"multiselect","required":true,"minItems":1,"maxItems":2,"custom":true,"options":[{"value":"concise","label":"简洁"},{"value":"detailed","label":"详细"}]},{"key":"q2","title":"继续","type":"boolean","required":true}]}}}`)
	ev, ok := normalizeEvent(raw)
	if !ok || ev.Form == nil || len(ev.Form.Fields) != 3 {
		t.Fatalf("event = %+v ok=%v", ev, ok)
	}
	multi := ev.Form.Fields[1]
	if multi.Type != "multiselect" || !multi.Required || multi.MinItems != 1 || multi.MaxItems != 2 {
		t.Fatalf("multiselect field = %+v", multi)
	}
	if len(multi.Options) != 2 || multi.Options[1].Value != "detailed" || multi.Options[1].Label != "详细" {
		t.Fatalf("multiselect options = %+v", multi.Options)
	}
	boolean := ev.Form.Fields[2]
	if boolean.Type != "boolean" || len(boolean.Options) != 2 {
		t.Fatalf("boolean field = %+v", boolean)
	}
	if boolean.Options[0].Value != "true" || boolean.Options[0].Label != "是" || boolean.Options[1].Value != "false" {
		t.Fatalf("boolean options = %+v", boolean.Options)
	}
}

func TestNormalizeV2SessionUsage(t *testing.T) {
	raw := []byte(`{"id":"evt_u","type":"session.usage.updated","data":{"sessionID":"ses_1","cost":0.024,"tokens":{"input":32214,"output":13351,"reasoning":11833,"cache":{"read":1354496,"write":0}}}}`)
	ev, ok := normalizeEvent(raw)
	if !ok || ev.Type != agent.EventUsage || ev.SessionID != "ses_1" {
		t.Fatalf("unexpected event: %+v ok=%v", ev, ok)
	}
	if ev.Cost != 0.024 {
		t.Fatalf("cost = %v", ev.Cost)
	}
	if ev.Tokens.Input != 32214 || ev.Tokens.Cache.Read != 1354496 {
		t.Fatalf("tokens = %+v", ev.Tokens)
	}
}

func TestNormalizeV2StepUsage(t *testing.T) {
	raw := []byte(`{"id":"evt_s","type":"session.step.ended","data":{"sessionID":"ses_1","assistantMessageID":"msg_1","cost":0.000054372,"tokens":{"input":138,"output":3,"reasoning":0,"cache":{"read":10624,"write":0}},"finish":"stop"}}`)
	ev, ok := normalizeEvent(raw)
	if !ok || ev.Type != agent.EventStepUsage || ev.AssistantMessageID != "msg_1" {
		t.Fatalf("unexpected event: %+v ok=%v", ev, ok)
	}
	if ev.Cost != 0.000054372 || ev.Tokens.Input != 138 || ev.Tokens.Cache.Read != 10624 {
		t.Fatalf("usage = cost %v tokens %+v", ev.Cost, ev.Tokens)
	}
}

func TestNormalizeV2MessageUsage(t *testing.T) {
	raw := []byte(`{"id":"evt_m","type":"message.updated","data":{"sessionID":"ses_1","info":{"id":"msg_1","role":"assistant","time":{"completed":1796401923840},"cost":0.00089505,"tokens":{"input":2103,"output":448,"reasoning":438,"cache":{"read":16000,"write":0}},"model":{"id":"deepseek-flash","providerID":"deepseek","variant":"default"}}}}`)
	ev, ok := normalizeEvent(raw)
	if !ok || ev.Type != agent.EventMessageDone || ev.SessionID != "ses_1" {
		t.Fatalf("unexpected event: %+v ok=%v", ev, ok)
	}
	if ev.Cost != 0.00089505 {
		t.Fatalf("cost = %v", ev.Cost)
	}
	if ev.Model.ProviderID != "deepseek" || ev.Model.ID != "deepseek-flash" {
		t.Fatalf("model = %+v", ev.Model)
	}
	if ev.Tokens.Total() != 18989 {
		t.Fatalf("tokens = %+v", ev.Tokens)
	}
}

func TestNormalizeV2FormConditionalField(t *testing.T) {
	raw := []byte(`{"id":"evt_10","type":"form.created","data":{"form":{"id":"frm_2","sessionID":"ses_1","title":"Conditional","fields":[{"key":"choice","type":"string","when":[{"key":"x","op":"eq","value":"y"}],"options":[{"value":"a","label":"A"}]}]}}}`)
	ev, ok := normalizeEvent(raw)
	if !ok || ev.Form == nil || len(ev.Form.Fields) != 1 {
		t.Fatalf("event = %+v ok=%v", ev, ok)
	}
	if !ev.Form.Fields[0].Conditional {
		t.Fatalf("field should be conditional: %+v", ev.Form.Fields[0])
	}
}

func TestNormalizeV2Interrupted(t *testing.T) {
	raw := []byte(`{"id":"evt_8","type":"session.execution.interrupted","data":{"sessionID":"ses_1","reason":"user"}}`)
	ev, ok := normalizeEvent(raw)
	if !ok || ev.Type != agent.EventInterrupted || ev.Status != "user" {
		t.Fatalf("unexpected event: %+v ok=%v", ev, ok)
	}
}

func TestNormalizeV2InboxDelivered(t *testing.T) {
	raw := []byte(`{"id":"evt_inbox","type":"session.inbox.delivered","data":{"sessionID":"ses_1"}}`)
	ev, ok := normalizeEvent(raw)
	if !ok || ev.Type != agent.EventSteerDelivered || ev.SessionID != "ses_1" {
		t.Fatalf("unexpected event: %+v ok=%v", ev, ok)
	}
}
