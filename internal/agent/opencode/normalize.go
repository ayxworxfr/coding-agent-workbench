package opencode

import (
	"encoding/json"
	"strings"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
)

type object map[string]json.RawMessage

func parseObject(raw json.RawMessage) object {
	if len(raw) == 0 || string(raw) == "null" {
		return object{}
	}
	var out object
	if err := json.Unmarshal(raw, &out); err != nil {
		return object{}
	}
	return out
}

func (o object) raw(key string) json.RawMessage { return o[key] }

func (o object) str(key string) string {
	var s string
	_ = json.Unmarshal(o[key], &s)
	return s
}

func (o object) obj(key string) object { return parseObject(o[key]) }

func (o object) number(key string) float64 {
	var n float64
	_ = json.Unmarshal(o[key], &n)
	return n
}

func (o object) boolean(key string) bool {
	var b bool
	_ = json.Unmarshal(o[key], &b)
	return b
}

func jsonText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var v any
	if json.Unmarshal(raw, &v) == nil {
		if b, err := json.Marshal(v); err == nil {
			return string(b)
		}
	}
	return string(raw)
}

// textOrdinal keys an OpenCode 2.x text block. The kernel's own client uses
// "text:<ordinal>" as the part ID, and both text.delta and text.ended carry
// the same ordinal for the same block.
func textOrdinal(props object) string {
	raw := props.raw("ordinal")
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	return "text:" + jsonText(raw)
}

// tokenUsage reads the kernel's token counters. Both 2.x message info and
// session usage events use the same {input,output,reasoning,cache} shape.
func tokenUsage(o object) agent.TokenUsage {
	return agent.TokenUsage{
		Input:     int64(o.number("input")),
		Output:    int64(o.number("output")),
		Reasoning: int64(o.number("reasoning")),
		Cache: agent.CacheUsage{
			Read:  int64(o.obj("cache").number("read")),
			Write: int64(o.obj("cache").number("write")),
		},
	}
}

// messageModel prefers the 2.x nested model object and falls back to the flat
// 1.x providerID/modelID fields.
func messageModel(info object) agent.ModelRef {
	model := info.obj("model")
	return agent.ModelRef{
		ProviderID: firstNonEmptyStr(model.str("providerID"), info.str("providerID")),
		ID:         firstNonEmptyStr(model.str("id"), info.str("modelID")),
	}
}

func stringSlice(raw json.RawMessage) []string {
	var out []string
	_ = json.Unmarshal(raw, &out)
	return out
}

func joined(parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}

func firstNonEmptyStr(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

func parseForm(o object) *agent.Form {
	form := &agent.Form{
		ID:        o.str("id"),
		SessionID: o.str("sessionID"),
		Title:     o.str("title"),
	}
	var rawFields []json.RawMessage
	if err := json.Unmarshal(o.raw("fields"), &rawFields); err != nil {
		return form
	}
	for _, raw := range rawFields {
		field := parseFormField(parseObject(raw))
		if field.Key == "" {
			continue
		}
		if field.Title == "" {
			field.Title = field.Key
		}
		form.Fields = append(form.Fields, field)
	}
	return form
}

func parseFormField(o object) agent.FormField {
	field := agent.FormField{
		Key:         firstNonEmptyStr(o.str("key"), o.str("name")),
		Title:       o.str("title"),
		Description: o.str("description"),
		Type:        o.str("type"),
		Required:    o.boolean("required"),
		Custom:      o.boolean("custom"),
		Hidden:      o.boolean("hidden"),
		MinItems:    int(o.number("minItems")),
		MaxItems:    int(o.number("maxItems")),
		Conditional: len(o.raw("when")) > 0 && !isEmptyJSON(o.raw("when")),
	}
	var options []struct {
		Value string `json:"value"`
		Label string `json:"label"`
	}
	_ = json.Unmarshal(o.raw("options"), &options)
	for _, opt := range options {
		if strings.TrimSpace(opt.Value) == "" {
			continue
		}
		label := strings.TrimSpace(opt.Label)
		if label == "" {
			label = opt.Value
		}
		field.Options = append(field.Options, agent.FormOption{Value: opt.Value, Label: label})
	}
	// Boolean fields carry no options; the kernel's own client renders them as
	// Yes/No, so synthesize the same choices for the button UI.
	if field.Type == "boolean" && len(field.Options) == 0 {
		field.Options = []agent.FormOption{
			{Value: "true", Label: "是"},
			{Value: "false", Label: "否"},
		}
	}
	return field
}

func isEmptyJSON(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s == "" || s == "null" || s == "[]" || s == "{}"
}

// normalizeEvent accepts both the global envelope
// {directory, payload:{id,type,properties}} and a bare event object.
func normalizeEvent(raw []byte) (agent.Event, bool) {
	var envelope struct {
		Payload    json.RawMessage `json:"payload"`
		ID         string          `json:"id"`
		Type       string          `json:"type"`
		Properties json.RawMessage `json:"properties"`
		Data       json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return agent.Event{}, false
	}
	head := envelope
	if len(envelope.Payload) > 0 && string(envelope.Payload) != "null" {
		if err := json.Unmarshal(envelope.Payload, &head); err != nil {
			return agent.Event{}, false
		}
	}
	if head.Type == "" {
		return agent.Event{}, false
	}
	if head.Type == "server.connected" {
		// streamOnce emits one synthetic connected event per handshake; drop
		// the kernel's duplicate so resync is not scheduled twice.
		return agent.Event{}, false
	}
	propsRaw := head.Properties
	if len(propsRaw) == 0 {
		propsRaw = head.Data
	}
	props := parseObject(propsRaw)
	ev := agent.Event{ID: head.ID, Type: head.Type, SessionID: props.str("sessionID"), Raw: append([]byte(nil), raw...)}

	switch head.Type {
	case "session.text.delta":
		ev.Type = agent.EventTextDelta
		ev.AssistantMessageID = props.str("assistantMessageID")
		ev.TextID = textOrdinal(props)
		ev.Delta = props.str("delta")
	case "session.text.ended":
		ev.Type = agent.EventText
		ev.AssistantMessageID = props.str("assistantMessageID")
		ev.TextID = textOrdinal(props)
		ev.Text = props.str("text")
	case "session.tool.input.started":
		ev.Type = agent.EventToolCalled
		ev.Tool = props.str("name")
		ev.ToolCallID = props.str("id")
		ev.AssistantMessageID = props.str("assistantMessageID")
	case "session.tool.input.ended":
		ev.Type = agent.EventToolCalled
		ev.ToolCallID = props.str("id")
		ev.AssistantMessageID = props.str("assistantMessageID")
		ev.Text = props.str("text")
	case "session.tool.called":
		ev.Type = agent.EventToolCalled
		ev.ToolCallID = props.str("id")
		ev.AssistantMessageID = props.str("assistantMessageID")
		ev.Text = jsonText(props.raw("input"))
	case "session.tool.success":
		ev.Type = agent.EventToolSuccess
		ev.ToolCallID = props.str("id")
		ev.AssistantMessageID = props.str("assistantMessageID")
		ev.Text = toolContentText(props.raw("content"))
	case "session.tool.failed":
		ev.Type = agent.EventToolFailed
		ev.ToolCallID = props.str("id")
		ev.AssistantMessageID = props.str("assistantMessageID")
		ev.Error = firstNonEmpty(jsonText(props.raw("error")), toolContentText(props.raw("content")))
	case "session.execution.started":
		ev.Type = agent.EventPrompted
	case "session.inbox.delivered":
		ev.Type = agent.EventSteerDelivered
	case "session.execution.succeeded":
		ev.Type = agent.EventIdle
		// Compaction runs as its own execution; the service consumes this
		// idle instead of treating it as the end of a user turn.
		ev.Status = "execution.succeeded"
	case "session.execution.failed":
		ev.Type = agent.EventRunError
		ev.Error = jsonText(props.raw("error"))
	case "session.execution.interrupted":
		ev.Type = agent.EventInterrupted
		ev.Status = props.str("reason")
	case "session.compaction.started":
		ev.Type = agent.EventCompactionStarted
		ev.Status = props.str("reason")
	case "session.compaction.ended":
		ev.Type = agent.EventCompactionEnded
		ev.Status = props.str("reason")
		ev.Cost = props.number("cost")
		ev.Tokens = tokenUsage(props.obj("tokens"))
	case "session.compaction.failed":
		ev.Type = agent.EventCompactionFailed
		ev.Status = props.str("reason")
		ev.Error = firstNonEmpty(props.obj("error").str("message"), jsonText(props.raw("error")))
	case "session.next.text.delta":
		ev.Type = agent.EventTextDelta
		ev.AssistantMessageID = props.str("assistantMessageID")
		ev.TextID = props.str("textID")
		ev.Delta = props.str("delta")
	case "session.next.text.ended":
		ev.Type = agent.EventText
		ev.AssistantMessageID = props.str("assistantMessageID")
		ev.TextID = props.str("textID")
		ev.Text = props.str("text")
	case "message.part.delta":
		if props.str("field") != "text" {
			return agent.Event{}, false
		}
		ev.Type = agent.EventTextDelta
		ev.MessageID = props.str("messageID")
		ev.TextID = props.str("partID")
		ev.Delta = props.str("delta")
	case "message.part.updated":
		part := props.obj("part")
		if ev.SessionID == "" {
			ev.SessionID = part.str("sessionID")
		}
		ev.MessageID = part.str("messageID")
		ev.TextID = part.str("id")
		switch part.str("type") {
		case "text":
			ev.Type = agent.EventText
			ev.Text = part.str("text")
		case "tool":
			ev.Type = agent.EventToolCalled
			ev.Tool = part.str("tool")
			ev.ToolCallID = part.str("callID")
			state := part.obj("state")
			ev.Text = jsonText(state.raw("input"))
			switch state.str("status") {
			case "completed", "success":
				ev.Type = agent.EventToolSuccess
				ev.Text = firstNonEmpty(jsonText(state.raw("output")), jsonText(state.raw("result")), ev.Text)
			case "error", "failed":
				ev.Type = agent.EventToolFailed
				ev.Error = firstNonEmpty(jsonText(state.raw("error")), jsonText(state.raw("output")))
			}
		default:
			return agent.Event{}, false
		}
	case "session.next.tool.called":
		ev.Type = agent.EventToolCalled
		ev.Tool = props.str("tool")
		ev.ToolCallID = props.str("callID")
		ev.AssistantMessageID = props.str("assistantMessageID")
		ev.Text = jsonText(props.raw("input"))
	case "session.next.tool.success":
		ev.Type = agent.EventToolSuccess
		ev.ToolCallID = props.str("callID")
		ev.AssistantMessageID = props.str("assistantMessageID")
		ev.Text = firstNonEmpty(jsonText(props.raw("result")), jsonText(props.raw("structured")), jsonText(props.raw("content")))
	case "session.next.tool.failed":
		ev.Type = agent.EventToolFailed
		ev.ToolCallID = props.str("callID")
		ev.AssistantMessageID = props.str("assistantMessageID")
		ev.Error = firstNonEmpty(jsonText(props.raw("error")), jsonText(props.raw("result")))
	case "permission.asked":
		ev.Type = agent.EventPermission
		if len(props.raw("action")) > 0 || len(props.raw("resources")) > 0 {
			ev.Permission = parseV2Permission(props)
		} else {
			ev.Permission = parseLegacyPermission(props)
		}
	case "permission.v2.asked":
		ev.Type = agent.EventPermission
		ev.Permission = parseV2Permission(props)
	case "question.asked", "question.v2.asked":
		ev.Type = agent.EventQuestion
		ev.Text = jsonText(props.raw("questions"))
		ev.ID = props.str("id")
	case "form.created":
		form := props.obj("form")
		ev.Type = agent.EventQuestion
		ev.ID = form.str("id")
		if ev.SessionID == "" {
			ev.SessionID = form.str("sessionID")
		}
		ev.Text = joined(form.str("title"), jsonText(form.raw("fields")))
		ev.Form = parseForm(form)
	case "session.idle":
		ev.Type = agent.EventIdle
	case "session.status":
		ev.Type = agent.EventStatus
		ev.Status = props.obj("status").str("type")
	case "session.error":
		ev.Type = agent.EventRunError
		ev.Error = jsonText(props.raw("error"))
	case "session.next.step.failed":
		ev.Type = agent.EventStepFailed
		ev.AssistantMessageID = props.str("assistantMessageID")
		ev.Error = jsonText(props.raw("error"))
	case "session.next.prompted", "session.next.prompt.admitted":
		ev.Type = agent.EventPrompted
		ev.MessageID = props.str("messageID")
	case "message.updated":
		info := props.obj("info")
		if ev.SessionID == "" {
			ev.SessionID = info.str("sessionID")
		}
		ev.MessageID = info.str("id")
		if info.str("role") == "assistant" && info.obj("time").number("completed") > 0 {
			ev.Type = agent.EventMessageDone
			ev.AssistantMessageID = ev.MessageID
			ev.Cost = info.number("cost")
			ev.Tokens = tokenUsage(info.obj("tokens"))
			ev.Model = messageModel(info)
		} else {
			return agent.Event{}, false
		}
	case "session.usage.updated":
		ev.Type = agent.EventUsage
		ev.Cost = props.number("cost")
		ev.Tokens = tokenUsage(props.obj("tokens"))
	case "session.step.ended", "session.step.failed":
		// The step event is the reliable per-step usage source; the 2.4.4
		// stream does not emit message.updated for every completed step.
		ev.Type = agent.EventStepUsage
		ev.AssistantMessageID = props.str("assistantMessageID")
		ev.Cost = props.number("cost")
		ev.Tokens = tokenUsage(props.obj("tokens"))
	default:
		return agent.Event{}, false
	}

	if ev.SessionID == "" && ev.Permission != nil {
		ev.SessionID = ev.Permission.SessionID
	}
	return ev, true
}

func parseLegacyPermission(props object) *agent.Permission {
	p := &agent.Permission{
		ID:        props.str("id"),
		SessionID: props.str("sessionID"),
		CallID:    props.obj("tool").str("callID"),
		Action:    props.str("permission"),
		Tool:      props.str("permission"),
		Patterns:  stringSlice(props.raw("patterns")),
	}
	metadata := props.obj("metadata")
	detail := firstNonEmpty(metadata.str("command"), metadata.str("filePath"), metadata.str("path"), metadata.str("description"))
	p.Summary = joined(p.Action, strings.Join(p.Patterns, " "), detail)
	return p
}

func parseV2Permission(props object) *agent.Permission {
	source := props.obj("source")
	p := &agent.Permission{
		ID:        props.str("id"),
		SessionID: props.str("sessionID"),
		CallID:    source.str("id"),
		Action:    props.str("action"),
		Tool:      props.str("action"),
		Patterns:  stringSlice(props.raw("resources")),
		V2:        true,
	}
	metadata := props.obj("metadata")
	detail := firstNonEmpty(metadata.str("command"), metadata.str("filePath"), metadata.str("path"), metadata.str("description"))
	p.Summary = joined(p.Action, strings.Join(p.Patterns, " "), detail, props.str("message"))
	return p
}

// toolContentText flattens OpenCode 2.x tool content
// ([{type:"text",text:"..."}]) into display text.
func toolContentText(raw json.RawMessage) string {
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var b strings.Builder
		for _, part := range parts {
			if part.Text != "" {
				b.WriteString(part.Text)
			}
		}
		if b.Len() > 0 {
			return b.String()
		}
	}
	return jsonText(raw)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
