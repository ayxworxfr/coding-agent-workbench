package claudecode

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
)

func TestParserTextStreamAndResult(t *testing.T) {
	p := newParser("ses_1")
	lines := []string{
		`{"type":"system","subtype":"init","session_id":"cli_1","model":"claude-sonnet-4-5","claude_code_version":"2.1.334"}`,
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_1","model":"claude-sonnet-4-5"}},"session_id":"cli_1"}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}},"session_id":"cli_1"}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hmm"}},"session_id":"cli_1"}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"hello"}},"session_id":"cli_1"}`,
		`{"type":"stream_event","event":{"type":"content_block_stop","index":1},"session_id":"cli_1"}`,
		`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"text","text":"hello"}]},"session_id":"cli_1"}`,
		`{"type":"result","subtype":"success","is_error":false,"total_cost_usd":0.05,"usage":{"input_tokens":10,"output_tokens":2,"cache_read_input_tokens":3,"cache_creation_input_tokens":1},"modelUsage":{"claude-sonnet-4-5":{"contextWindow":200000}},"session_id":"cli_1"}`,
	}
	var events []agent.Event
	for _, line := range lines {
		events = append(events, p.handleLine([]byte(line))...)
	}
	var deltas, texts, usages, steps, idles int
	for _, ev := range events {
		if ev.SessionID != "ses_1" {
			t.Fatalf("event routed to %q, want ses_1", ev.SessionID)
		}
		switch ev.Type {
		case agent.EventTextDelta:
			deltas++
			if ev.AssistantMessageID != "msg_1" || ev.TextID != "text:1" || ev.Delta != "hello" {
				t.Fatalf("delta = %+v", ev)
			}
		case agent.EventText:
			texts++
			if ev.AssistantMessageID != "msg_1" || ev.TextID != "text:1" || ev.Text != "hello" {
				t.Fatalf("text = %+v", ev)
			}
		case agent.EventUsage:
			usages++
			if ev.Cost != 0.05 || ev.Tokens.Input != 10 || ev.Tokens.Output != 2 || ev.Tokens.Cache.Read != 3 || ev.Tokens.Cache.Write != 1 {
				t.Fatalf("usage = %+v", ev)
			}
		case agent.EventStepUsage:
			steps++
			if ev.Model.ProviderID != "anthropic" || ev.Model.ID != "claude-sonnet-4-5" || ev.ContextLimit != 200000 {
				t.Fatalf("step usage = %+v", ev)
			}
			if ev.Tokens.Total() != 16 {
				t.Fatalf("step tokens = %+v", ev.Tokens)
			}
		case agent.EventIdle:
			idles++
		case agent.EventRunError:
			t.Fatalf("unexpected error event: %+v", ev)
		}
	}
	if deltas != 1 || texts != 1 || usages != 1 || steps != 1 || idles != 1 {
		t.Fatalf("counts deltas=%d texts=%d usages=%d steps=%d idles=%d", deltas, texts, usages, steps, idles)
	}
}

func TestParserStepUsageTracksLatestCall(t *testing.T) {
	p := newParser("ses_1")
	lines := []string{
		`{"type":"system","subtype":"init","session_id":"cli_1","model":"deepseek-flash"}`,
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_1","model":"deepseek-flash","usage":{"input_tokens":1000,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}}`,
		`{"type":"stream_event","event":{"type":"message_delta","usage":{"output_tokens":50}}}`,
		`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"tool_use","id":"call_1","name":"Bash","input":{"command":"echo hi"}}],"usage":{"input_tokens":1000,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}`,
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_2","model":"deepseek-flash","usage":{"input_tokens":100,"output_tokens":0,"cache_read_input_tokens":1000,"cache_creation_input_tokens":0}}}}`,
		`{"type":"stream_event","event":{"type":"message_delta","usage":{"input_tokens":100,"output_tokens":20,"cache_read_input_tokens":1000,"cache_creation_input_tokens":0}}}`,
		`{"type":"assistant","message":{"id":"msg_2","content":[{"type":"text","text":"done"}],"usage":{"input_tokens":100,"output_tokens":0,"cache_read_input_tokens":1000,"cache_creation_input_tokens":0}}}`,
		`{"type":"result","subtype":"success","is_error":false,"total_cost_usd":0.05,"usage":{"input_tokens":1100,"output_tokens":70,"cache_read_input_tokens":1000,"cache_creation_input_tokens":0},"modelUsage":{"deepseek-flash":{"inputTokens":1100,"outputTokens":70,"cacheReadInputTokens":1000,"cacheCreationInputTokens":0,"contextWindow":1000000,"costUSD":0.05,"costBasis":"unknown"}}}`,
	}
	var events []agent.Event
	for _, line := range lines {
		events = append(events, p.handleLine([]byte(line))...)
	}
	var stepTotals []int64
	for _, ev := range events {
		switch ev.Type {
		case agent.EventStepUsage:
			stepTotals = append(stepTotals, ev.Tokens.Total())
		case agent.EventUsage:
			// Session token totals stay cumulative (from modelUsage), even
			// though the context stat uses only the latest call.
			if ev.Tokens.Total() != 2170 {
				t.Fatalf("session tokens = %+v", ev.Tokens)
			}
		}
	}
	if len(stepTotals) != 3 || stepTotals[0] != 1050 || stepTotals[1] != 1120 || stepTotals[2] != 1120 {
		t.Fatalf("step totals = %v, want [1050 1120 1120]", stepTotals)
	}
}

func TestParserUsesConfiguredModelPricing(t *testing.T) {
	p := newParser("ses_1")
	pricing := map[string]ModelPricing{
		"deepseek-flash": {Input: 0.15, Output: 0.6, CacheRead: 0.003, CacheWrite: 0.15},
	}
	p.costFunc = func(models map[string]modelUsage, total float64) float64 {
		return costFromModelUsage(models, total, pricing)
	}
	events := p.handleLine([]byte(`{"type":"result","subtype":"success","total_cost_usd":3.628993,"usage":{"input_tokens":1,"output_tokens":1},"modelUsage":{"deepseek-flash":{"inputTokens":1100,"outputTokens":70,"cacheReadInputTokens":1000,"cacheCreationInputTokens":0,"costUSD":3.628993,"costBasis":"unknown"}}}`))
	want := (1100*0.15 + 70*0.6 + 1000*0.003) / 1e6
	var found bool
	for _, ev := range events {
		if ev.Type == agent.EventUsage {
			found = true
			if diff := ev.Cost - want; diff > 1e-12 || diff < -1e-12 {
				t.Fatalf("cost = %v, want %v", ev.Cost, want)
			}
		}
	}
	if !found {
		t.Fatalf("missing usage event: %+v", events)
	}
	if p.lastResult == nil || p.lastResult.TotalCostUSD != want {
		t.Fatalf("lastResult cost = %+v, want %v", p.lastResult, want)
	}
}

func TestParserAssistantFallbackWithoutStreamEvents(t *testing.T) {
	p := newParser("ses_1")
	lines := []string{
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_1","model":"sonnet"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"streamed"}}}`,
		`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"text","text":"streamed"}]}}`,
		`{"type":"assistant","message":{"id":"msg_2","content":[{"type":"text","text":"complete only"}]}}`,
	}
	var events []agent.Event
	for _, line := range lines {
		events = append(events, p.handleLine([]byte(line))...)
	}
	var sawFallback bool
	for _, ev := range events {
		if ev.Type == agent.EventText && ev.AssistantMessageID == "msg_2" {
			sawFallback = true
			if ev.Text != "complete only" {
				t.Fatalf("fallback text = %+v", ev)
			}
		}
		if ev.Type == agent.EventText && ev.AssistantMessageID == "msg_1" {
			t.Fatalf("streamed message text should not be duplicated: %+v", ev)
		}
	}
	if !sawFallback {
		t.Fatalf("missing fallback text event: %+v", events)
	}
}

func TestParserToolEvents(t *testing.T) {
	p := newParser("ses_1")
	lines := []string{
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_1","model":"sonnet"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"call_1","name":"Bash"}}}`,
		`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"tool_use","id":"call_1","name":"Bash","input":{"command":"echo hi","description":"Print hi"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"hi\n","is_error":false}]}}`,
		`{"type":"assistant","message":{"id":"msg_2","content":[{"type":"tool_use","id":"call_2","name":"Write","input":{"file_path":"/tmp/x"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_2","content":[{"type":"text","text":"denied by policy"}],"is_error":true}]}}`,
	}
	var events []agent.Event
	for _, line := range lines {
		events = append(events, p.handleLine([]byte(line))...)
	}
	var calls, successes, failures int
	for _, ev := range events {
		switch ev.Type {
		case agent.EventToolCalled:
			calls++
			if ev.ToolCallID == "call_1" && ev.Text != "" {
				var input map[string]any
				if err := json.Unmarshal([]byte(ev.Text), &input); err != nil || input["command"] != "echo hi" {
					t.Fatalf("tool input = %q (%v)", ev.Text, err)
				}
			}
			if ev.ToolCallID == "call_1" && ev.Tool != "Bash" {
				t.Fatalf("tool name = %q", ev.Tool)
			}
		case agent.EventToolSuccess:
			successes++
			if ev.ToolCallID != "call_1" || ev.Text != "hi\n" {
				t.Fatalf("tool success = %+v", ev)
			}
		case agent.EventToolFailed:
			failures++
			if ev.ToolCallID != "call_2" || !strings.Contains(ev.Error, "denied by policy") {
				t.Fatalf("tool failure = %+v", ev)
			}
		}
	}
	if calls < 2 || successes != 1 || failures != 1 {
		t.Fatalf("counts calls=%d successes=%d failures=%d", calls, successes, failures)
	}
}

func TestParserErrorResult(t *testing.T) {
	p := newParser("ses_1")
	events := p.handleLine([]byte(`{"type":"result","subtype":"error_max_turns","is_error":true,"result":"Reached max turns (3)","total_cost_usd":0.02,"usage":{"input_tokens":5,"output_tokens":1},"modelUsage":{"sonnet":{"contextWindow":200000}}}`))
	var runErr string
	sawIdle := false
	for _, ev := range events {
		if ev.Type == agent.EventRunError {
			runErr = ev.Error
		}
		if ev.Type == agent.EventIdle {
			sawIdle = true
		}
	}
	if runErr != "Reached max turns (3)" {
		t.Fatalf("run error = %q, events = %+v", runErr, events)
	}
	if sawIdle {
		t.Fatalf("error result must not emit idle: %+v", events)
	}
}

func TestParserCompactStatus(t *testing.T) {
	p := newParser("ses_1")
	for _, line := range fakeCompactLines {
		p.handleLine([]byte(line))
	}
	if !p.compactBoundary || p.compactResult != "success" {
		t.Fatalf("compact state = boundary:%v result:%q", p.compactBoundary, p.compactResult)
	}
	if failed, msg := p.compactFailure(""); failed || msg != "" {
		t.Fatalf("successful compact reported failure: %v %q", failed, msg)
	}

	q := newParser("ses_1")
	for _, line := range fakeCompactFailLines {
		q.handleLine([]byte(line))
	}
	if q.compactBoundary || q.compactResult != "failed" {
		t.Fatalf("failed compact state = boundary:%v result:%q", q.compactBoundary, q.compactResult)
	}
	if failed, msg := q.compactFailure(""); !failed || msg != "Not enough messages to compact." {
		t.Fatalf("failed compact outcome = %v %q", failed, msg)
	}
}

func TestParserIgnoresMalformedLines(t *testing.T) {
	p := newParser("ses_1")
	if events := p.handleLine([]byte("not json")); len(events) != 0 {
		t.Fatalf("malformed line produced events: %+v", events)
	}
	if events := p.handleLine([]byte(`{"type":"system","subtype":"status","status":"requesting"}`)); len(events) != 0 {
		t.Fatalf("status line produced events: %+v", events)
	}
}

func TestResultQueueMetadata(t *testing.T) {
	p := newParser("ses_1")
	line := `{"type":"result","subtype":"success","is_error":false,"queued_turn_count":1,"user_message_uuids":["u1","u2"],"session_id":"cli_session"}`
	p.handleLine([]byte(line))
	if p.lastResult == nil {
		t.Fatal("lastResult is nil")
	}
	if p.lastResult.QueuedTurnCount != 1 {
		t.Fatalf("queued_turn_count = %d, want 1", p.lastResult.QueuedTurnCount)
	}
	if len(p.lastResult.UserMessageUUIDs) != 2 || p.lastResult.UserMessageUUIDs[0] != "u1" || p.lastResult.UserMessageUUIDs[1] != "u2" {
		t.Fatalf("user_message_uuids = %v", p.lastResult.UserMessageUUIDs)
	}
}
