package claudecode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
)

const (
	controlKindPermission = "permission"
	controlKindQuestion   = "question"
)

// controlRequest is one CLI -> host control_request frame from the stream-json
// protocol. Only can_use_tool is acted on; other subtypes receive an error
// response so the CLI never waits forever on a host that does not handle them.
type controlRequest struct {
	RequestID               string
	Subtype                 string
	ToolName                string
	Input                   json.RawMessage
	ToolUseID               string
	Description             string
	PermissionSuggestions   json.RawMessage
	RequiresUserInteraction bool
}

type controlEnvelope struct {
	Type      string          `json:"type"`
	RequestID string          `json:"request_id"`
	Request   json.RawMessage `json:"request"`
}

func parseControlRequest(raw []byte) (controlRequest, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return controlRequest{}, false
	}
	var env controlEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Type != "control_request" {
		return controlRequest{}, false
	}
	var req struct {
		Subtype                 string          `json:"subtype"`
		ToolName                string          `json:"tool_name"`
		Input                   json.RawMessage `json:"input"`
		ToolUseID               string          `json:"tool_use_id"`
		Description             string          `json:"description"`
		PermissionSuggestions   json.RawMessage `json:"permission_suggestions"`
		RequiresUserInteraction bool            `json:"requires_user_interaction"`
	}
	if len(bytes.TrimSpace(env.Request)) > 0 && string(bytes.TrimSpace(env.Request)) != "null" {
		if err := json.Unmarshal(env.Request, &req); err != nil {
			return controlRequest{}, false
		}
	}
	return controlRequest{
		RequestID:               env.RequestID,
		Subtype:                 req.Subtype,
		ToolName:                req.ToolName,
		Input:                   req.Input,
		ToolUseID:               req.ToolUseID,
		Description:             req.Description,
		PermissionSuggestions:   req.PermissionSuggestions,
		RequiresUserInteraction: req.RequiresUserInteraction,
	}, true
}

func parseControlCancel(raw []byte) (string, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return "", false
	}
	var env struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || env.Type != "control_cancel_request" || env.RequestID == "" {
		return "", false
	}
	return env.RequestID, true
}

type askQuestionInput struct {
	Questions []askQuestion `json:"questions"`
}

type askQuestion struct {
	Question    string      `json:"question"`
	Header      string      `json:"header"`
	MultiSelect bool        `json:"multiSelect"`
	Options     []askOption `json:"options"`
}

type askOption struct {
	Label       string `json:"label"`
	Description string `json:"description"`
	Preview     string `json:"preview"`
}

// questionForm maps an AskUserQuestion tool input onto the workbench's
// transport-neutral form model. Each question becomes a single-select or
// multiselect field whose option values are the labels Claude expects back.
func (r controlRequest) questionForm(sessionID string) (agent.Form, askQuestionInput) {
	form := agent.Form{
		ID:        r.RequestID,
		SessionID: sessionID,
		Title:     "需要确认",
		CallID:    r.ToolUseID,
	}
	var in askQuestionInput
	if err := json.Unmarshal(r.Input, &in); err != nil {
		return form, in
	}
	if len(in.Questions) == 1 && strings.TrimSpace(in.Questions[0].Header) != "" {
		form.Title = strings.TrimSpace(in.Questions[0].Header)
	}
	for i, q := range in.Questions {
		title := strings.TrimSpace(q.Question)
		if title == "" {
			title = strings.TrimSpace(q.Header)
		}
		field := agent.FormField{
			Key:      fmt.Sprintf("q%d", i),
			Title:    title,
			Type:     "string",
			Required: true,
		}
		if q.MultiSelect {
			field.Type = "multiselect"
		}
		var descriptions []string
		for _, opt := range q.Options {
			label := strings.TrimSpace(opt.Label)
			if label == "" {
				continue
			}
			field.Options = append(field.Options, agent.FormOption{Value: label, Label: label})
			if d := strings.TrimSpace(opt.Description); d != "" {
				descriptions = append(descriptions, label+"："+d)
			}
		}
		if len(descriptions) > 0 {
			field.Description = strings.Join(descriptions, "\n")
		}
		form.Fields = append(form.Fields, field)
	}
	return form, in
}

func permissionFromControl(sessionID string, ctrl controlRequest) agent.Permission {
	summary := strings.TrimSpace(string(ctrl.Input))
	if summary == "" || summary == "null" {
		summary = ctrl.Description
	}
	tool := strings.TrimSpace(ctrl.ToolName)
	if tool == "" {
		tool = "tool"
	}
	return agent.Permission{
		ID:        ctrl.RequestID,
		SessionID: sessionID,
		CallID:    ctrl.ToolUseID,
		Tool:      tool,
		Action:    tool,
		Summary:   summary,
	}
}

// pendingControl is one unanswered can_use_tool request owned by a running
// prompt process.
type pendingControl struct {
	kind     string
	request  controlRequest
	form     agent.Form
	question askQuestionInput
}

func successControlResponse(requestID string, payload any) map[string]any {
	return map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": requestID,
			"response":   payload,
		},
	}
}

func errorControlResponse(requestID, message string) map[string]any {
	return map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "error",
			"request_id": requestID,
			"error":      message,
		},
	}
}

func allowControlPayload(pc *pendingControl, decision string) map[string]any {
	payload := map[string]any{
		"behavior":     "allow",
		"updatedInput": rawInput(pc.request.Input),
	}
	if decision == "always" {
		if suggestions := rawSuggestions(pc.request.PermissionSuggestions); suggestions != nil {
			payload["updatedPermissions"] = suggestions
		} else {
			payload["updatedPermissions"] = []map[string]any{{
				"type":        "addRules",
				"rules":       []map[string]any{{"toolName": pc.request.ToolName}},
				"behavior":    "allow",
				"destination": "session",
			}}
		}
	}
	return payload
}

func denyControlPayload(message string) map[string]any {
	return map[string]any{
		"behavior":  "deny",
		"message":   message,
		"interrupt": false,
	}
}

func questionAnswerPayload(pc *pendingControl, answer map[string]any) map[string]any {
	answers := make(map[string]string, len(pc.question.Questions))
	for i, q := range pc.question.Questions {
		key := fmt.Sprintf("q%d", i)
		value, ok := answer[key]
		text := "[No preference]"
		if ok {
			if formatted := formatAnswerValue(value); strings.TrimSpace(formatted) != "" {
				text = formatted
			}
		}
		answers[q.Question] = text
	}
	updated := map[string]any{
		"answers": answers,
	}
	if obj, ok := rawInputObject(pc.request.Input); ok {
		for k, v := range obj {
			updated[k] = v
		}
	}
	return map[string]any{
		"behavior":     "allow",
		"updatedInput": updated,
	}
}

func formatAnswerValue(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case []string:
		return strings.Join(v, ", ")
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			if text := strings.TrimSpace(fmt.Sprint(item)); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, ", ")
	case bool:
		return strconv.FormatBool(v)
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

func rawInput(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return json.RawMessage("{}")
	}
	return raw
}

func rawInputObject(raw json.RawMessage) (map[string]any, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return map[string]any{}, true
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, false
	}
	if obj == nil {
		obj = map[string]any{}
	}
	return obj, true
}

func rawSuggestions(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" || string(trimmed) == "[]" {
		return nil
	}
	return raw
}
