package claudecode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
)

// providerID is the synthetic provider reported for Claude Code. Model IDs in
// the stream are the actual model names (for example "sonnet" or
// "deepseek-flash" behind an Anthropic-compatible gateway).
const providerID = "anthropic"

type rawUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
}

func (u rawUsage) tokenUsage() agent.TokenUsage {
	return agent.TokenUsage{
		Input:  u.InputTokens,
		Output: u.OutputTokens,
		Cache: agent.CacheUsage{
			Read:  u.CacheReadInputTokens,
			Write: u.CacheCreationInputTokens,
		},
	}
}

type modelUsage struct {
	InputTokens              int64   `json:"inputTokens"`
	OutputTokens             int64   `json:"outputTokens"`
	CacheReadInputTokens     int64   `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int64   `json:"cacheCreationInputTokens"`
	ContextWindow            int64   `json:"contextWindow"`
	CostUSD                  float64 `json:"costUSD"`
	CanonicalModel           string  `json:"canonicalModel"`
	CostBasis                string  `json:"costBasis"`
}

// parser turns one Claude Code stream-json line sequence into normalized
// agent events. A prompt owns one parser; it is not safe for concurrent use.
//
// Claude Code emits both partial API events (--include-partial-messages) and
// complete assistant/user messages. Text is streamed via content_block_delta
// and finalized on content_block_stop; the complete assistant event is the
// fallback when no partial events arrived (for example a non-streaming proxy).
type parser struct {
	sessionID    string
	initModel    string
	messageID    string
	messageModel string
	messageStart rawUsage
	blocks       map[int]*contentState
	streamed     map[string]bool // assistant message ID -> text streamed
	textCount    map[string]int  // assistant message ID -> fallback text blocks

	// Per-API-call usage for the context display. result.usage sums every
	// main-loop call in a turn, which is not the context window occupancy,
	// so message_delta usage (or the last assistant message as a fallback)
	// is the source for EventStepUsage.
	lastStepTokens      agent.TokenUsage
	sawStepUsage        bool
	lastAssistantTokens agent.TokenUsage

	// costFunc, when set, prices modelUsage token counters and replaces
	// Claude Code's total_cost_usd for models it does not recognize.
	costFunc func(map[string]modelUsage, float64) float64

	// Compaction status lines from headless /compact. A too-short session
	// reports a successful result line with explanatory text and no
	// compact_boundary, so the system status is authoritative for failure.
	compactBoundary bool
	compactResult   string
	compactError    string
	lastResult      *resultLine
}

type contentState struct {
	kind string // "text" or "tool_use"
	text strings.Builder
}

func newParser(sessionID string) *parser {
	return &parser{
		sessionID: sessionID,
		blocks:    make(map[int]*contentState),
		streamed:  make(map[string]bool),
		textCount: make(map[string]int),
	}
}

type lineEnvelope struct {
	Type          string          `json:"type"`
	Subtype       string          `json:"subtype"`
	Event         json.RawMessage `json:"event"`
	Message       json.RawMessage `json:"message"`
	Model         string          `json:"model"`
	SessionID     string          `json:"session_id"`
	Result        json.RawMessage `json:"result"`
	Status        string          `json:"status"`
	CompactResult string          `json:"compact_result"`
	CompactError  string          `json:"compact_error"`
}

func (p *parser) handleLine(raw []byte) []agent.Event {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	var env lineEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil
	}
	switch env.Type {
	case "system":
		switch env.Subtype {
		case "init":
			if env.Model != "" {
				p.initModel = env.Model
			}
		case "compact_boundary":
			p.compactBoundary = true
		case "status":
			if env.CompactResult != "" {
				p.compactResult = env.CompactResult
			}
			if env.CompactError != "" {
				p.compactError = env.CompactError
			}
		}
		return nil
	case "stream_event":
		return p.handleStreamEvent(env.Event)
	case "assistant":
		return p.handleAssistant(env.Message)
	case "user":
		return p.handleUser(env.Message)
	case "result":
		return p.handleResult(raw)
	case "control_request", "control_response", "control_cancel_request":
		// Handled by the client's control-protocol loop, not as turn events.
		return nil
	default:
		return nil
	}
}

type apiStreamEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message *struct {
		ID    string    `json:"id"`
		Model string    `json:"model"`
		Usage *rawUsage `json:"usage"`
	} `json:"message"`
	ContentBlock *struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
		Text string `json:"text"`
	} `json:"content_block"`
	Delta *struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"delta"`
	Usage *rawUsage `json:"usage"`
}

func (p *parser) handleStreamEvent(raw json.RawMessage) []agent.Event {
	var ev apiStreamEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		return nil
	}
	switch ev.Type {
	case "message_start":
		p.messageStart = rawUsage{}
		p.messageModel = ""
		if ev.Message != nil {
			if ev.Message.ID != "" {
				p.messageID = ev.Message.ID
			}
			if ev.Message.Model != "" {
				p.messageModel = ev.Message.Model
				p.initModel = ev.Message.Model
			}
			if ev.Message.Usage != nil {
				p.messageStart = *ev.Message.Usage
			}
		}
		p.blocks = make(map[int]*contentState)
		return nil
	case "message_delta":
		if ev.Usage == nil {
			return nil
		}
		usage := mergeCallUsage(p.messageStart, *ev.Usage)
		tokens := usage.tokenUsage()
		if tokens.Total() == 0 {
			return nil
		}
		p.lastStepTokens = tokens
		p.sawStepUsage = true
		model := p.messageModel
		if model == "" {
			model = p.initModel
		}
		var modelRef agent.ModelRef
		if model != "" {
			modelRef = agent.ModelRef{ProviderID: providerID, ID: model}
		}
		return []agent.Event{{
			Type:      agent.EventStepUsage,
			SessionID: p.sessionID,
			Tokens:    tokens,
			Model:     modelRef,
		}}
	case "content_block_start":
		if ev.ContentBlock == nil {
			return nil
		}
		switch ev.ContentBlock.Type {
		case "text":
			p.blocks[ev.Index] = &contentState{kind: "text"}
			return nil
		case "tool_use":
			p.blocks[ev.Index] = &contentState{kind: "tool_use"}
			return []agent.Event{{
				Type:               agent.EventToolCalled,
				SessionID:          p.sessionID,
				AssistantMessageID: p.messageID,
				ToolCallID:         ev.ContentBlock.ID,
				Tool:               ev.ContentBlock.Name,
			}}
		default:
			p.blocks[ev.Index] = &contentState{kind: ev.ContentBlock.Type}
			return nil
		}
	case "content_block_delta":
		if ev.Delta == nil || ev.Delta.Type != "text_delta" || ev.Delta.Text == "" {
			return nil
		}
		block := p.blocks[ev.Index]
		if block == nil {
			block = &contentState{kind: "text"}
			p.blocks[ev.Index] = block
		}
		block.text.WriteString(ev.Delta.Text)
		if p.messageID != "" {
			p.streamed[p.messageID] = true
		}
		return []agent.Event{{
			Type:               agent.EventTextDelta,
			SessionID:          p.sessionID,
			AssistantMessageID: p.messageID,
			TextID:             blockTextID(ev.Index),
			Delta:              ev.Delta.Text,
		}}
	case "content_block_stop":
		block := p.blocks[ev.Index]
		if block == nil || block.kind != "text" {
			return nil
		}
		text := block.text.String()
		if text == "" {
			return nil
		}
		return []agent.Event{{
			Type:               agent.EventText,
			SessionID:          p.sessionID,
			AssistantMessageID: p.messageID,
			TextID:             blockTextID(ev.Index),
			Text:               text,
		}}
	default:
		return nil
	}
}

type assistantMessage struct {
	ID      string         `json:"id"`
	Model   string         `json:"model"`
	Usage   *rawUsage      `json:"usage"`
	Content []contentBlock `json:"content"`
}

type contentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

func (p *parser) handleAssistant(raw json.RawMessage) []agent.Event {
	if len(raw) == 0 {
		return nil
	}
	var msg assistantMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return nil
	}
	if msg.Model != "" && p.initModel == "" {
		p.initModel = msg.Model
	}
	if msg.Usage != nil {
		tokens := msg.Usage.tokenUsage()
		if tokens.Total() > 0 {
			p.lastAssistantTokens = tokens
		}
	}
	var events []agent.Event
	for _, block := range msg.Content {
		switch block.Type {
		case "text":
			if strings.TrimSpace(block.Text) == "" {
				continue
			}
			// Partial stream events already emitted this message's text with
			// the stream block key; use the complete message only as fallback.
			if msg.ID != "" && p.streamed[msg.ID] {
				continue
			}
			n := p.textCount[msg.ID]
			p.textCount[msg.ID] = n + 1
			events = append(events, agent.Event{
				Type:               agent.EventText,
				SessionID:          p.sessionID,
				AssistantMessageID: msg.ID,
				TextID:             fmt.Sprintf("fallback:%d", n),
				Text:               block.Text,
			})
		case "tool_use":
			events = append(events, agent.Event{
				Type:               agent.EventToolCalled,
				SessionID:          p.sessionID,
				AssistantMessageID: msg.ID,
				ToolCallID:         block.ID,
				Tool:               block.Name,
				Text:               rawJSONObject(block.Input),
			})
		}
	}
	return events
}

type userMessage struct {
	Content []contentBlock `json:"content"`
}

func (p *parser) handleUser(raw json.RawMessage) []agent.Event {
	if len(raw) == 0 {
		return nil
	}
	var msg userMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return nil
	}
	var events []agent.Event
	for _, block := range msg.Content {
		if block.Type != "tool_result" {
			continue
		}
		text := toolResultText(block.Content)
		if block.IsError {
			events = append(events, agent.Event{
				Type:       agent.EventToolFailed,
				SessionID:  p.sessionID,
				ToolCallID: block.ToolUseID,
				Error:      text,
			})
			continue
		}
		events = append(events, agent.Event{
			Type:       agent.EventToolSuccess,
			SessionID:  p.sessionID,
			ToolCallID: block.ToolUseID,
			Text:       text,
		})
	}
	return events
}

type resultLine struct {
	Subtype           string                `json:"subtype"`
	IsError           bool                  `json:"is_error"`
	Result            json.RawMessage       `json:"result"`
	Error             json.RawMessage       `json:"error"`
	TotalCostUSD      float64               `json:"total_cost_usd"`
	Usage             *rawUsage             `json:"usage"`
	ModelUsage        map[string]modelUsage `json:"modelUsage"`
	PermissionDenials []json.RawMessage     `json:"permission_denials"`
	// QueuedTurnCount is >0 when Claude Code will process at least one more
	// queued user turn after this result. UserMessageUUIDs names the user
	// frames consumed by this turn, excluding any steer put back into the queue.
	QueuedTurnCount  int      `json:"queued_turn_count"`
	UserMessageUUIDs []string `json:"user_message_uuids"`
}

func (p *parser) handleResult(raw []byte) []agent.Event {
	var rl resultLine
	if err := json.Unmarshal(raw, &rl); err != nil {
		return nil
	}
	if p.costFunc != nil {
		rl.TotalCostUSD = p.costFunc(rl.ModelUsage, rl.TotalCostUSD)
	}
	copied := rl
	p.lastResult = &copied
	model := resultModel(p.initModel, rl.ModelUsage)
	contextLimit := int64(0)
	if mu, ok := rl.ModelUsage[model]; ok {
		contextLimit = mu.ContextWindow
	}
	cumulative := tokensFromModelUsage(rl.ModelUsage)
	if cumulative.Total() == 0 && rl.Usage != nil {
		cumulative = rl.Usage.tokenUsage()
	}
	// Prefer the latest API call's usage over result.usage, which sums every
	// call in the turn and can exceed the actual context several times over.
	lastTokens := p.lastStepTokens
	if !p.sawStepUsage || lastTokens.Total() == 0 {
		lastTokens = p.lastAssistantTokens
	}
	if lastTokens.Total() == 0 && rl.Usage != nil {
		lastTokens = rl.Usage.tokenUsage()
	}
	var modelRef agent.ModelRef
	if model != "" {
		modelRef = agent.ModelRef{ProviderID: providerID, ID: model}
	}
	events := []agent.Event{
		{Type: agent.EventUsage, SessionID: p.sessionID, Cost: rl.TotalCostUSD, Tokens: cumulative},
		{Type: agent.EventStepUsage, SessionID: p.sessionID, Tokens: lastTokens, Model: modelRef, ContextLimit: contextLimit},
	}
	if rl.IsError || (rl.Subtype != "" && rl.Subtype != "success") {
		events = append(events, agent.Event{Type: agent.EventRunError, SessionID: p.sessionID, Error: resultError(rl)})
	} else {
		events = append(events, agent.Event{Type: agent.EventIdle, SessionID: p.sessionID})
	}
	return events
}

// mergeCallUsage combines message_start usage (prompt-side counters) with
// message_delta usage (which may omit input/cache counters on Anthropic-style
// streams).
func mergeCallUsage(start, delta rawUsage) rawUsage {
	out := delta
	if out.InputTokens == 0 {
		out.InputTokens = start.InputTokens
	}
	if out.CacheReadInputTokens == 0 {
		out.CacheReadInputTokens = start.CacheReadInputTokens
	}
	if out.CacheCreationInputTokens == 0 {
		out.CacheCreationInputTokens = start.CacheCreationInputTokens
	}
	if out.OutputTokens == 0 {
		out.OutputTokens = start.OutputTokens
	}
	return out
}

// resultModel prefers the model the init event named and falls back to the
// modelUsage entry with the highest cost (or the first name for determinism).
func resultModel(initModel string, usage map[string]modelUsage) string {
	if len(usage) == 0 {
		return initModel
	}
	if initModel != "" {
		if _, ok := usage[initModel]; ok {
			return initModel
		}
	}
	names := make([]string, 0, len(usage))
	for name := range usage {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		ci, cj := usage[names[i]].CostUSD, usage[names[j]].CostUSD
		if ci != cj {
			return ci > cj
		}
		return names[i] < names[j]
	})
	return names[0]
}

func resultError(rl resultLine) string {
	if msg := rawText(rl.Result); msg != "" {
		return msg
	}
	if msg := rawText(rl.Error); msg != "" {
		return msg
	}
	if rl.Subtype != "" && rl.Subtype != "success" {
		return "claude code: " + rl.Subtype
	}
	return "claude code reported an error"
}

// compactFailure reports whether the compact stream ended without a summary.
// The returned message is empty when no result text exists and the caller
// should fall back to the process exit error.
func (p *parser) compactFailure(lastText string) (bool, string) {
	if rl := p.lastResult; rl != nil && (rl.IsError || (rl.Subtype != "" && rl.Subtype != "success")) {
		return true, resultError(*rl)
	}
	if p.compactResult == "failed" {
		msg := strings.TrimSpace(p.compactError)
		if msg == "" && p.lastResult != nil {
			msg = strings.TrimSpace(rawText(p.lastResult.Result))
		}
		if msg == "" {
			msg = strings.TrimSpace(lastText)
		}
		if msg == "" {
			msg = "claude code compaction failed"
		}
		return true, msg
	}
	if !p.compactBoundary && p.compactResult != "success" {
		if p.lastResult != nil {
			if msg := strings.TrimSpace(rawText(p.lastResult.Result)); msg != "" {
				return true, msg
			}
		}
		return true, ""
	}
	return false, ""
}

func blockTextID(index int) string {
	return "text:" + fmt.Sprint(index)
}

func rawJSONObject(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	return string(raw)
}

func rawText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var obj struct {
		Message string `json:"message"`
		Text    string `json:"text"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		if obj.Message != "" {
			return obj.Message
		}
		if obj.Text != "" {
			return obj.Text
		}
	}
	return string(raw)
}

// toolResultText flattens a tool_result content value, which the API may send
// as a plain string or as an array of content blocks.
func toolResultText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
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
	return string(raw)
}
