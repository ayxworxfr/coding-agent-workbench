package claudecode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
)

func TestMain(m *testing.M) {
	if os.Getenv("GO_FAKE_CLAUDE") == "1" {
		runFakeClaude()
		return
	}
	os.Exit(m.Run())
}

func runFakeClaude() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "--version" {
		fmt.Println("2.1.334 (Claude Code)")
		return
	}
	if p := os.Getenv("FAKE_CLAUDE_ARGS_FILE"); p != "" {
		_ = os.WriteFile(p, []byte(strings.Join(args, "\n")), 0o600)
	}
	if p := os.Getenv("FAKE_CLAUDE_CWD_FILE"); p != "" {
		cwd, _ := os.Getwd()
		_ = os.WriteFile(p, []byte(cwd), 0o600)
	}
	streamInput := false
	for i, arg := range args {
		if arg == "--input-format" && i+1 < len(args) && args[i+1] == "stream-json" {
			streamInput = true
		}
	}
	var reader *bufio.Reader
	var input []byte
	if streamInput {
		reader = bufio.NewReader(os.Stdin)
		line, _ := reader.ReadBytes('\n')
		input = []byte(strings.TrimSpace(string(line)))
	} else {
		input, _ = io.ReadAll(os.Stdin)
	}
	if p := os.Getenv("FAKE_CLAUDE_STDIN_FILE"); p != "" {
		_ = os.WriteFile(p, input, 0o600)
	}
	switch os.Getenv("FAKE_CLAUDE_SCENARIO") {
	case "text":
		writeLines(fakeTextLines)
	case "tool":
		writeLines(fakeToolLines)
	case "multi":
		writeLines(fakeMultiLines)
	case "error":
		writeLines(fakeErrorLines)
	case "compact":
		writeLines(fakeCompactLines)
	case "compact_fail":
		writeLines(fakeCompactFailLines)
	case "permission":
		runFakePermission(reader)
	case "question":
		runFakeQuestion(reader)
	case "models":
		runFakeModels(input)
	case "steer_absorbed":
		runFakeSteerAbsorbed(reader)
	case "steer_queued":
		runFakeSteerQueued(reader)
	case "hang":
		fmt.Println(fakeInitLine)
		time.Sleep(60 * time.Second)
	case "crash":
		fmt.Fprintln(os.Stderr, "fatal: fake claude failed to start")
		os.Exit(2)
	default:
		fmt.Fprintln(os.Stderr, "unknown FAKE_CLAUDE_SCENARIO")
		os.Exit(2)
	}
}

func runFakeSteerAbsorbed(reader *bufio.Reader) {
	writeLines([]string{
		fakeInitLine,
		`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"text","text":"first"}]},"session_id":"cli_session"}`,
	})
	_, id := readFakeSteer(reader)
	writeLines([]string{
		`{"type":"assistant","message":{"id":"msg_2","content":[{"type":"text","text":"second"}]},"session_id":"cli_session"}`,
		`{"type":"result","subtype":"success","is_error":false,"queued_turn_count":0,"user_message_uuids":["` + id + `"],"session_id":"cli_session"}`,
	})
}

func runFakeSteerQueued(reader *bufio.Reader) {
	writeLines([]string{
		fakeInitLine,
		`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"text","text":"first"}]},"session_id":"cli_session"}`,
	})
	_, id := readFakeSteer(reader)
	writeLines([]string{
		`{"type":"result","subtype":"success","is_error":false,"queued_turn_count":1,"user_message_uuids":[],"session_id":"cli_session"}`,
		`{"type":"assistant","message":{"id":"msg_2","content":[{"type":"text","text":"second"}]},"session_id":"cli_session"}`,
		`{"type":"result","subtype":"success","is_error":false,"queued_turn_count":0,"user_message_uuids":["` + id + `"],"session_id":"cli_session"}`,
	})
}

func readFakeSteer(reader *bufio.Reader) (string, string) {
	line, _ := reader.ReadBytes('\n')
	trimmed := strings.TrimSpace(string(line))
	if p := os.Getenv("FAKE_CLAUDE_STEER_FILE"); p != "" {
		_ = os.WriteFile(p, []byte(trimmed), 0o600)
	}
	var frame struct {
		UUID string `json:"uuid"`
	}
	_ = json.Unmarshal([]byte(trimmed), &frame)
	return trimmed, frame.UUID
}

func readFakeControl(reader *bufio.Reader) string {
	if reader == nil {
		return ""
	}
	line, _ := reader.ReadBytes('\n')
	text := strings.TrimSpace(string(line))
	if p := os.Getenv("FAKE_CLAUDE_CONTROL_FILE"); p != "" {
		_ = os.WriteFile(p, []byte(text), 0o600)
	}
	return text
}

const (
	fakePermissionRequest = `{"type":"control_request","request_id":"req_perm_1","request":{"subtype":"can_use_tool","tool_name":"Write","display_name":"Write","input":{"file_path":"/tmp/demo.txt","content":"hello"},"description":"demo.txt","permission_suggestions":[{"type":"setMode","mode":"acceptEdits","destination":"session"}],"tool_use_id":"call_write_1"}}`
	fakeAskInput          = `{"questions":[{"question":"Which fruit?","header":"Fruit","multiSelect":false,"options":[{"label":"Apple","description":"Red fruit"},{"label":"Banana","description":"Yellow fruit"}]},{"question":"Which colors?","header":"Colors","multiSelect":true,"options":[{"label":"Red","description":""},{"label":"Blue","description":""}]}]}`
)

func runFakePermission(reader *bufio.Reader) {
	writeLines([]string{
		fakeInitLine,
		`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"tool_use","id":"call_write_1","name":"Write","input":{"file_path":"/tmp/demo.txt","content":"hello"}}]},"session_id":"cli_session"}`,
		fakePermissionRequest,
	})
	raw := readFakeControl(reader)
	allowed := strings.Contains(raw, `"behavior":"allow"`)
	if allowed {
		writeLines([]string{
			`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_write_1","content":"File created","is_error":false}]},"session_id":"cli_session"}`,
			`{"type":"assistant","message":{"id":"msg_2","content":[{"type":"text","text":"done"}]},"session_id":"cli_session"}`,
			fakeResultLine,
		})
		return
	}
	writeLines([]string{
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_write_1","content":"denied","is_error":true}]},"session_id":"cli_session"}`,
		`{"type":"assistant","message":{"id":"msg_2","content":[{"type":"text","text":"denied"}]},"session_id":"cli_session"}`,
		fakeResultLine,
	})
}

func runFakeModels(input []byte) {
	var req struct {
		RequestID string `json:"request_id"`
		Request   struct {
			Subtype string `json:"subtype"`
		} `json:"request"`
	}
	_ = json.Unmarshal(input, &req)
	if req.Request.Subtype != "initialize" {
		return
	}
	response := map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": req.RequestID,
			"response": map[string]any{
				"models": []map[string]any{
					{"value": "default", "resolvedModel": "claude-sonnet-4-5", "displayName": "Default (recommended)"},
					{"value": "sonnet", "resolvedModel": "claude-sonnet-4-5", "displayName": "Sonnet"},
					{"value": "haiku", "resolvedModel": "claude-haiku-4-5", "displayName": "Haiku"},
				},
			},
		},
	}
	raw, _ := json.Marshal(response)
	fmt.Println(string(raw))
}

func runFakeQuestion(reader *bufio.Reader) {
	fmt.Println(fakeInitLine)
	fmt.Println(`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"tool_use","id":"call_ask_1","name":"AskUserQuestion","input":` + fakeAskInput + `}]},"session_id":"cli_session"}`)
	fmt.Println(`{"type":"control_request","request_id":"req_ask_1","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","display_name":"AskUserQuestion","input":` + fakeAskInput + `,"tool_use_id":"call_ask_1","requires_user_interaction":true}}`)
	readFakeControl(reader)
	fmt.Println(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_ask_1","content":"answered","is_error":false}]},"session_id":"cli_session"}`)
	fmt.Println(`{"type":"assistant","message":{"id":"msg_2","content":[{"type":"text","text":"thanks"}]},"session_id":"cli_session"}`)
	fmt.Println(fakeResultLine)
}

func writeLines(lines []string) {
	for _, line := range lines {
		fmt.Println(line)
	}
}

const (
	fakeInitLine   = `{"type":"system","subtype":"init","session_id":"cli_session","model":"claude-sonnet-4-5","claude_code_version":"2.1.334"}`
	fakeResultLine = `{"type":"result","subtype":"success","is_error":false,"total_cost_usd":0.05,"usage":{"input_tokens":10,"output_tokens":2,"cache_read_input_tokens":3,"cache_creation_input_tokens":1},"modelUsage":{"claude-sonnet-4-5":{"contextWindow":200000,"costUSD":0.05}},"session_id":"cli_session"}`
)

var fakeTextLines = []string{
	fakeInitLine,
	`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_1","model":"claude-sonnet-4-5"}},"session_id":"cli_session"}`,
	`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}},"session_id":"cli_session"}`,
	`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hel"}},"session_id":"cli_session"}`,
	`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}},"session_id":"cli_session"}`,
	`{"type":"stream_event","event":{"type":"content_block_stop","index":0},"session_id":"cli_session"}`,
	`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"text","text":"hello"}]},"session_id":"cli_session"}`,
	fakeResultLine,
}

var fakeToolLines = []string{
	fakeInitLine,
	`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_1","model":"claude-sonnet-4-5"}},"session_id":"cli_session"}`,
	`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"call_1","name":"Bash"}},"session_id":"cli_session"}`,
	`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"tool_use","id":"call_1","name":"Bash","input":{"command":"echo hi"}}]},"session_id":"cli_session"}`,
	`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"hi\n","is_error":false}]},"session_id":"cli_session"}`,
	`{"type":"assistant","message":{"id":"msg_2","content":[{"type":"text","text":"done"}]},"session_id":"cli_session"}`,
	fakeResultLine,
}

var fakeMultiLines = []string{
	`{"type":"system","subtype":"init","session_id":"cli_session","model":"deepseek-flash","claude_code_version":"2.1.346"}`,
	`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_1","model":"deepseek-flash","usage":{"input_tokens":1000,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}},"session_id":"cli_session"}`,
	`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"call_1","name":"Bash"}},"session_id":"cli_session"}`,
	`{"type":"stream_event","event":{"type":"message_delta","usage":{"output_tokens":50}},"session_id":"cli_session"}`,
	`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"tool_use","id":"call_1","name":"Bash","input":{"command":"echo hi"}}],"usage":{"input_tokens":1000,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}},"session_id":"cli_session"}`,
	`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"hi\n","is_error":false}]},"session_id":"cli_session"}`,
	`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_2","model":"deepseek-flash","usage":{"input_tokens":100,"output_tokens":0,"cache_read_input_tokens":1000,"cache_creation_input_tokens":0}}},"session_id":"cli_session"}`,
	`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}},"session_id":"cli_session"}`,
	`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done"}},"session_id":"cli_session"}`,
	`{"type":"stream_event","event":{"type":"content_block_stop","index":0},"session_id":"cli_session"}`,
	`{"type":"stream_event","event":{"type":"message_delta","usage":{"input_tokens":100,"output_tokens":20,"cache_read_input_tokens":1000,"cache_creation_input_tokens":0}},"session_id":"cli_session"}`,
	`{"type":"assistant","message":{"id":"msg_2","content":[{"type":"text","text":"done"}],"usage":{"input_tokens":100,"output_tokens":0,"cache_read_input_tokens":1000,"cache_creation_input_tokens":0}},"session_id":"cli_session"}`,
	`{"type":"result","subtype":"success","is_error":false,"total_cost_usd":3.628993,"usage":{"input_tokens":1100,"output_tokens":70,"cache_read_input_tokens":1000,"cache_creation_input_tokens":0},"modelUsage":{"deepseek-flash":{"inputTokens":1100,"outputTokens":70,"cacheReadInputTokens":1000,"cacheCreationInputTokens":0,"contextWindow":1000000,"costUSD":3.628993,"costBasis":"unknown"}},"session_id":"cli_session"}`,
}

var fakeErrorLines = []string{
	fakeInitLine,
	`{"type":"result","subtype":"error_max_turns","is_error":true,"result":"Reached max turns","total_cost_usd":0.02,"usage":{"input_tokens":5,"output_tokens":1},"modelUsage":{"claude-sonnet-4-5":{"contextWindow":200000}},"session_id":"cli_session"}`,
}

const fakeCompactResultLine = `{"type":"result","subtype":"success","is_error":false,"result":"","total_cost_usd":0.09,"usage":{"input_tokens":0,"output_tokens":0},"modelUsage":{"claude-sonnet-4-5":{"inputTokens":20,"outputTokens":4,"cacheReadInputTokens":3,"cacheCreationInputTokens":1,"contextWindow":200000,"costUSD":0.09}},"session_id":"cli_session"}`

var fakeCompactLines = []string{
	`{"type":"system","subtype":"status","status":"compacting","session_id":"cli_session"}`,
	`{"type":"system","subtype":"status","status":null,"compact_result":"success","session_id":"cli_session"}`,
	fakeInitLine,
	`{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"manual","pre_tokens":100,"post_tokens":40},"session_id":"cli_session"}`,
	`{"type":"user","message":{"role":"user","content":"summary"},"session_id":"cli_session"}`,
	fakeCompactResultLine,
}

var fakeCompactFailLines = []string{
	`{"type":"system","subtype":"status","status":"compacting","session_id":"cli_session"}`,
	`{"type":"system","subtype":"status","status":null,"compact_result":"failed","compact_error":"Not enough messages to compact.","session_id":"cli_session"}`,
	fakeInitLine,
	`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"text","text":"Not enough messages to compact."}]},"session_id":"cli_session"}`,
	`{"type":"result","subtype":"success","is_error":false,"result":"Not enough messages to compact.","total_cost_usd":0.09,"usage":{"input_tokens":0,"output_tokens":0},"modelUsage":{"claude-sonnet-4-5":{"inputTokens":20,"outputTokens":4,"cacheReadInputTokens":3,"cacheCreationInputTokens":1,"contextWindow":200000,"costUSD":0.09}},"session_id":"cli_session"}`,
}

func newFakeClient(t *testing.T, scenario string, extra Config) (*Client, context.Context, context.CancelFunc) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}
	t.Setenv("GO_FAKE_CLAUDE", "1")
	t.Setenv("FAKE_CLAUDE_SCENARIO", scenario)
	cfg := extra
	cfg.Binary = exe
	c := New(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return c, ctx, cancel
}

func collectUntil(t *testing.T, events <-chan agent.Event, want string) []agent.Event {
	t.Helper()
	timeout := time.NewTimer(15 * time.Second)
	defer timeout.Stop()
	var got []agent.Event
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatalf("event stream closed before %s; got %+v", want, got)
			}
			got = append(got, ev)
			if ev.Type == want {
				return got
			}
		case <-timeout.C:
			t.Fatalf("timed out waiting for %s; got %+v", want, got)
		}
	}
}

func containsPair(args []string, key, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == key && args[i+1] == value {
			return true
		}
	}
	return false
}

func hasArg(args []string, key string) bool {
	for _, arg := range args {
		if arg == key {
			return true
		}
	}
	return false
}

func TestPromptStreamsTextAndUsage(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args")
	cwdFile := filepath.Join(t.TempDir(), "cwd")
	stdinFile := filepath.Join(t.TempDir(), "stdin")
	t.Setenv("FAKE_CLAUDE_ARGS_FILE", argsFile)
	t.Setenv("FAKE_CLAUDE_CWD_FILE", cwdFile)
	t.Setenv("FAKE_CLAUDE_STDIN_FILE", stdinFile)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())

	c, ctx, cancel := newFakeClient(t, "text", Config{
		Model:          "claude-sonnet-4-5",
		PermissionMode: "acceptEdits",
		AllowedTools:   []string{"Bash", "Read"},
	})
	events := c.Stream(ctx)
	workdir := t.TempDir()
	session, err := c.CreateSession(ctx, "hello", workdir)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := c.Prompt(ctx, session, "hello prompt"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	got := collectUntil(t, events, agent.EventIdle)

	var deltas, texts int
	for _, ev := range got {
		if ev.SessionID != session.ID {
			t.Fatalf("event session = %q, want %q", ev.SessionID, session.ID)
		}
		switch ev.Type {
		case agent.EventTextDelta:
			deltas++
		case agent.EventText:
			texts++
			if ev.Text != "hello" {
				t.Fatalf("text event = %+v", ev)
			}
		case agent.EventStepUsage:
			if ev.Model.ID != "claude-sonnet-4-5" || ev.ContextLimit != 200000 || ev.Tokens.Total() != 16 {
				t.Fatalf("step usage = %+v", ev)
			}
		case agent.EventRunError:
			t.Fatalf("unexpected error: %+v", ev)
		}
	}
	if deltas != 2 || texts != 1 {
		t.Fatalf("deltas=%d texts=%d; events=%+v", deltas, texts, got)
	}

	rawArgs, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(string(rawArgs)), "\n")
	for _, required := range []string{"--print", "--verbose", "--include-partial-messages"} {
		if !hasArg(args, required) {
			t.Fatalf("args missing %q: %v", required, args)
		}
	}
	if !containsPair(args, "--output-format", "stream-json") ||
		!containsPair(args, "--input-format", "stream-json") ||
		!containsPair(args, "--model", "claude-sonnet-4-5") ||
		!containsPair(args, "--permission-mode", "acceptEdits") ||
		!containsPair(args, "--allowedTools", "Bash,Read") ||
		!containsPair(args, "--session-id", session.ID) ||
		!hasArg(args, "--permission-prompt-tool=stdio") {
		t.Fatalf("unexpected args: %v", args)
	}
	if hasArg(args, "--resume") {
		t.Fatalf("new session should not use --resume: %v", args)
	}

	rawCWD, _ := os.ReadFile(cwdFile)
	wantCWD, _ := filepath.EvalSymlinks(workdir)
	gotCWD, _ := filepath.EvalSymlinks(strings.TrimSpace(string(rawCWD)))
	if gotCWD != wantCWD {
		t.Fatalf("cwd = %q, want %q", gotCWD, wantCWD)
	}
	rawStdin, _ := os.ReadFile(stdinFile)
	var userMsg struct {
		Type    string `json:"type"`
		Message struct {
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
		ParentToolUseID any `json:"parent_tool_use_id"`
	}
	if err := json.Unmarshal(rawStdin, &userMsg); err != nil {
		t.Fatalf("stdin is not a stream-json user message: %v (%q)", err, string(rawStdin))
	}
	if userMsg.Type != "user" || userMsg.Message.Role != "user" || len(userMsg.Message.Content) != 1 ||
		userMsg.Message.Content[0].Type != "text" || userMsg.Message.Content[0].Text != "hello prompt" {
		t.Fatalf("stdin message = %+v", userMsg)
	}

	usage, err := c.SessionInfo(ctx, session.ID)
	if err != nil {
		t.Fatalf("session info: %v", err)
	}
	if usage.Cost != 0.05 || usage.Model.ID != "claude-sonnet-4-5" {
		t.Fatalf("session usage = %+v", usage)
	}
	providers, err := c.ListProviders(ctx)
	if err != nil || len(providers) != 1 || len(providers[0].Models) != 1 {
		t.Fatalf("providers = %+v err=%v", providers, err)
	}
	if providers[0].Models[0].ContextLimit != 200000 {
		t.Fatalf("model context limit = %+v", providers[0].Models[0])
	}
	cancel()
}

func TestPromptResumesExistingSession(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args")
	t.Setenv("FAKE_CLAUDE_ARGS_FILE", argsFile)
	cfgDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfgDir)
	const sessionID = "a53543a1-966f-4be1-ac8c-e4500ceb89e6"
	projectDir := filepath.Join(cfgDir, "projects", "-tmp-project")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(projectDir, sessionID+".jsonl")
	content := `{"type":"cost-state","sessionId":"` + sessionID + `","totalCostUSD":0.12,"modelUsage":{"claude-sonnet-4-5":{"inputTokens":100,"outputTokens":20,"cacheReadInputTokens":50,"cacheCreationInputTokens":0}}}` + "\n"
	if err := os.WriteFile(transcript, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	c, ctx, _ := newFakeClient(t, "text", Config{})
	events := c.Stream(ctx)
	session := agent.Session{ID: sessionID, Directory: t.TempDir()}

	usage, err := c.SessionInfo(ctx, sessionID)
	if err != nil || usage.Cost != 0.12 || usage.Model.ID != "claude-sonnet-4-5" || usage.Tokens.Total() != 170 {
		t.Fatalf("transcript usage = %+v err=%v", usage, err)
	}

	if err := c.Prompt(ctx, session, "again"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	collectUntil(t, events, agent.EventIdle)

	rawArgs, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(string(rawArgs)), "\n")
	if !containsPair(args, "--resume", sessionID) {
		t.Fatalf("expected --resume %s: %v", sessionID, args)
	}
	if hasArg(args, "--session-id") {
		t.Fatalf("resumed session should not pass --session-id: %v", args)
	}
}

func TestPromptToolEvents(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	c, ctx, _ := newFakeClient(t, "tool", Config{})
	events := c.Stream(ctx)
	session, _ := c.CreateSession(ctx, "tool", t.TempDir())
	if err := c.Prompt(ctx, session, "run echo"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	got := collectUntil(t, events, agent.EventIdle)
	var called, succeeded int
	for _, ev := range got {
		switch ev.Type {
		case agent.EventToolCalled:
			called++
			if ev.ToolCallID == "call_1" && ev.Tool == "Bash" && strings.Contains(ev.Text, "echo hi") {
				// matched
			}
		case agent.EventToolSuccess:
			succeeded++
			if ev.ToolCallID != "call_1" || ev.Text != "hi\n" {
				t.Fatalf("tool success = %+v", ev)
			}
		}
	}
	if called < 2 || succeeded != 1 {
		t.Fatalf("called=%d succeeded=%d events=%+v", called, succeeded, got)
	}
}

func TestPromptErrorResult(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	c, ctx, _ := newFakeClient(t, "error", Config{})
	events := c.Stream(ctx)
	session, _ := c.CreateSession(ctx, "err", t.TempDir())
	if err := c.Prompt(ctx, session, "go"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	got := collectUntil(t, events, agent.EventRunError)
	for _, ev := range got {
		if ev.Type == agent.EventIdle {
			t.Fatalf("error result emitted idle: %+v", got)
		}
		if ev.Type == agent.EventRunError && ev.Error != "Reached max turns" {
			t.Fatalf("error = %q", ev.Error)
		}
	}
}

func TestPromptCrashReportsStderr(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	c, ctx, _ := newFakeClient(t, "crash", Config{})
	events := c.Stream(ctx)
	session, _ := c.CreateSession(ctx, "crash", t.TempDir())
	if err := c.Prompt(ctx, session, "go"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	got := collectUntil(t, events, agent.EventRunError)
	var msg string
	for _, ev := range got {
		if ev.Type == agent.EventRunError {
			msg = ev.Error
		}
	}
	if !strings.Contains(msg, "fatal: fake claude failed to start") {
		t.Fatalf("exit message = %q", msg)
	}
}

func TestAbortStopsPrompt(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	c, ctx, _ := newFakeClient(t, "hang", Config{})
	events := c.Stream(ctx)
	session, _ := c.CreateSession(ctx, "hang", t.TempDir())
	if err := c.Prompt(ctx, session, "wait"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	collectUntil(t, events, agent.EventPrompted)

	abortCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.Abort(abortCtx, session.ID); err != nil {
		t.Fatalf("abort: %v", err)
	}
	got := collectUntil(t, events, agent.EventInterrupted)
	for _, ev := range got {
		if ev.Type == agent.EventRunError {
			t.Fatalf("aborted prompt produced an error: %+v", got)
		}
	}
	if err := c.Abort(abortCtx, "missing-session"); err != nil {
		t.Fatalf("abort unknown session: %v", err)
	}
}

func TestStreamShutdownAbortsRunningPrompt(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	c, ctx, cancel := newFakeClient(t, "hang", Config{})
	events := c.Stream(ctx)
	session, _ := c.CreateSession(ctx, "hang", t.TempDir())
	if err := c.Prompt(ctx, session, "wait"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	collectUntil(t, events, agent.EventPrompted)
	cancel()
	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case _, ok := <-events:
			if !ok {
				return
			}
		case <-timeout.C:
			t.Fatal("event channel did not close after stream cancellation")
		}
	}
}

func TestHealth(t *testing.T) {
	c, ctx, _ := newFakeClient(t, "text", Config{})
	version, err := c.Health(ctx)
	if err != nil {
		t.Fatalf("health: %v", err)
	}
	if version != "2.1.334 (Claude Code)" {
		t.Fatalf("version = %q", version)
	}
}

func TestPromptRejectsSecondRunForSession(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	c, ctx, _ := newFakeClient(t, "hang", Config{})
	events := c.Stream(ctx)
	session, _ := c.CreateSession(ctx, "hang", t.TempDir())
	if err := c.Prompt(ctx, session, "first"); err != nil {
		t.Fatalf("first prompt: %v", err)
	}
	collectUntil(t, events, agent.EventPrompted)
	if err := c.Prompt(ctx, session, "second"); err == nil {
		t.Fatal("expected the second prompt on the same session to be rejected")
	}
	abortCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.Abort(abortCtx, session.ID); err != nil {
		t.Fatalf("abort: %v", err)
	}
}

func TestCompactResumesSessionAndEmitsEvents(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args")
	stdinFile := filepath.Join(t.TempDir(), "stdin")
	t.Setenv("FAKE_CLAUDE_ARGS_FILE", argsFile)
	t.Setenv("FAKE_CLAUDE_STDIN_FILE", stdinFile)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())

	c, ctx, _ := newFakeClient(t, "compact", Config{Model: "claude-sonnet-4-5"})
	events := c.Stream(ctx)
	session, err := c.CreateSession(ctx, "compact", t.TempDir())
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := c.Compact(ctx, session.ID); err != nil {
		t.Fatalf("compact: %v", err)
	}
	got := collectUntil(t, events, agent.EventIdle)

	var started, ended, failed, usage int
	var idleStatus string
	for _, ev := range got {
		if ev.SessionID != session.ID {
			t.Fatalf("event session = %q, want %q", ev.SessionID, session.ID)
		}
		switch ev.Type {
		case agent.EventCompactionStarted:
			started++
		case agent.EventCompactionEnded:
			ended++
		case agent.EventCompactionFailed:
			failed++
		case agent.EventUsage:
			usage++
			if ev.Cost != 0.09 || ev.Tokens.Total() != 28 {
				t.Fatalf("usage event = %+v", ev)
			}
		case agent.EventIdle:
			idleStatus = ev.Status
		}
	}
	if started != 1 || ended != 1 || failed != 0 || usage != 1 {
		t.Fatalf("started=%d ended=%d failed=%d usage=%d events=%+v", started, ended, failed, usage, got)
	}
	if idleStatus != "execution.succeeded" {
		t.Fatalf("idle status = %q", idleStatus)
	}

	rawArgs, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(string(rawArgs)), "\n")
	if !containsPair(args, "--resume", session.ID) || hasArg(args, "--session-id") {
		t.Fatalf("compact args = %v", args)
	}
	rawStdin, _ := os.ReadFile(stdinFile)
	if string(rawStdin) != "/compact" {
		t.Fatalf("stdin = %q", string(rawStdin))
	}
	sessionUsage, err := c.SessionInfo(ctx, session.ID)
	if err != nil {
		t.Fatalf("session info: %v", err)
	}
	if sessionUsage.Cost != 0.09 || sessionUsage.Model.ID != "claude-sonnet-4-5" || sessionUsage.Tokens.Total() != 28 {
		t.Fatalf("session usage = %+v", sessionUsage)
	}
}

func TestCompactFailureEmitsFailed(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	c, ctx, _ := newFakeClient(t, "compact_fail", Config{})
	events := c.Stream(ctx)
	session, _ := c.CreateSession(ctx, "compact", t.TempDir())
	if err := c.Compact(ctx, session.ID); err != nil {
		t.Fatalf("compact: %v", err)
	}
	got := collectUntil(t, events, agent.EventIdle)
	var failed, ended int
	var errMsg string
	for _, ev := range got {
		switch ev.Type {
		case agent.EventCompactionFailed:
			failed++
			errMsg = ev.Error
		case agent.EventCompactionEnded:
			ended++
		case agent.EventIdle:
			if ev.Status != "execution.succeeded" {
				t.Fatalf("idle = %+v", ev)
			}
		}
	}
	if failed != 1 || ended != 0 || errMsg != "Not enough messages to compact." {
		t.Fatalf("failed=%d ended=%d err=%q events=%+v", failed, ended, errMsg, got)
	}
}

func TestCompactCrashReportsStderr(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	c, ctx, _ := newFakeClient(t, "crash", Config{})
	events := c.Stream(ctx)
	session, _ := c.CreateSession(ctx, "compact", t.TempDir())
	if err := c.Compact(ctx, session.ID); err != nil {
		t.Fatalf("compact: %v", err)
	}
	got := collectUntil(t, events, agent.EventIdle)
	var errMsg string
	for _, ev := range got {
		if ev.Type == agent.EventCompactionFailed {
			errMsg = ev.Error
		}
	}
	if !strings.Contains(errMsg, "fatal: fake claude failed to start") {
		t.Fatalf("failure = %q events=%+v", errMsg, got)
	}
}

func TestControlRepliesWithoutRun(t *testing.T) {
	c := New(Config{})
	forms, err := c.PendingForms(context.Background(), "ses_1")
	if err != nil || len(forms) != 0 {
		t.Fatalf("pending forms = %+v err=%v", forms, err)
	}
	if err := c.ReplyForm(context.Background(), "ses_1", "f1", nil); !errors.Is(err, agent.ErrNotFound) {
		t.Fatalf("reply form err = %v", err)
	}
	if err := c.CancelForm(context.Background(), "ses_1", "f1"); err != nil {
		t.Fatalf("cancel form err = %v", err)
	}
	err = c.ResolvePermission(context.Background(), agent.Permission{ID: "p1", SessionID: "ses_1"}, "once")
	if !errors.Is(err, agent.ErrNotFound) {
		t.Fatalf("resolve permission err = %v", err)
	}
}

type fakeControlResponse struct {
	Type     string `json:"type"`
	Response struct {
		Subtype   string `json:"subtype"`
		RequestID string `json:"request_id"`
		Response  struct {
			Behavior           string           `json:"behavior"`
			Message            string           `json:"message"`
			UpdatedInput       map[string]any   `json:"updatedInput"`
			UpdatedPermissions []map[string]any `json:"updatedPermissions"`
		} `json:"response"`
	} `json:"response"`
}

func readFakeControlResponse(t *testing.T, path string) fakeControlResponse {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var raw []byte
	var err error
	for {
		raw, err = os.ReadFile(path)
		if err == nil && len(strings.TrimSpace(string(raw))) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("read control response: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	var resp fakeControlResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("parse control response: %v (%q)", err, string(raw))
	}
	if resp.Type != "control_response" || resp.Response.Subtype != "success" {
		t.Fatalf("control response envelope = %+v (%s)", resp, raw)
	}
	return resp
}

func TestPermissionControlFlow(t *testing.T) {
	cases := []struct {
		name           string
		decision       string
		behavior       string
		wantPermission bool
		wantSuccess    bool
	}{
		{name: "once", decision: "once", behavior: "allow", wantSuccess: true},
		{name: "always", decision: "always", behavior: "allow", wantPermission: true, wantSuccess: true},
		{name: "reject", decision: "reject", behavior: "deny"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			controlFile := filepath.Join(t.TempDir(), "control")
			t.Setenv("FAKE_CLAUDE_CONTROL_FILE", controlFile)
			t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
			c, ctx, _ := newFakeClient(t, "permission", Config{})
			events := c.Stream(ctx)
			session, err := c.CreateSession(ctx, "perm", t.TempDir())
			if err != nil {
				t.Fatalf("create session: %v", err)
			}
			if err := c.Prompt(ctx, session, "write file"); err != nil {
				t.Fatalf("prompt: %v", err)
			}
			got := collectUntil(t, events, agent.EventPermission)
			var perm *agent.Permission
			for _, ev := range got {
				if ev.Type == agent.EventPermission {
					perm = ev.Permission
				}
			}
			if perm == nil || perm.ID != "req_perm_1" || perm.SessionID != session.ID ||
				perm.CallID != "call_write_1" || perm.Tool != "Write" ||
				!strings.Contains(perm.Summary, "/tmp/demo.txt") {
				t.Fatalf("permission event = %+v", perm)
			}
			if _, err := c.PendingForms(ctx, session.ID); err != nil {
				t.Fatalf("pending forms: %v", err)
			}
			if err := c.ResolvePermission(ctx, *perm, tc.decision); err != nil {
				t.Fatalf("resolve permission: %v", err)
			}
			resp := readFakeControlResponse(t, controlFile)
			if resp.Response.RequestID != "req_perm_1" || resp.Response.Response.Behavior != tc.behavior {
				t.Fatalf("control response = %+v", resp)
			}
			if tc.behavior == "allow" && resp.Response.Response.UpdatedInput["file_path"] != "/tmp/demo.txt" {
				t.Fatalf("updatedInput = %+v", resp.Response.Response.UpdatedInput)
			}
			if tc.wantPermission != (len(resp.Response.Response.UpdatedPermissions) > 0) {
				t.Fatalf("updatedPermissions = %+v", resp.Response.Response.UpdatedPermissions)
			}
			if tc.behavior == "deny" && !strings.Contains(resp.Response.Response.Message, "拒绝") {
				t.Fatalf("deny message = %q", resp.Response.Response.Message)
			}
			rest := collectUntil(t, events, agent.EventIdle)
			var toolSuccess, toolFailed, runErr bool
			for _, ev := range rest {
				switch ev.Type {
				case agent.EventToolSuccess:
					if ev.ToolCallID == "call_write_1" {
						toolSuccess = true
					}
				case agent.EventToolFailed:
					if ev.ToolCallID == "call_write_1" {
						toolFailed = true
					}
				case agent.EventRunError:
					runErr = true
				}
			}
			if runErr || toolSuccess != tc.wantSuccess || toolFailed != !tc.wantSuccess {
				t.Fatalf("toolSuccess=%v toolFailed=%v runErr=%v events=%+v", toolSuccess, toolFailed, runErr, rest)
			}
			err = c.ResolvePermission(ctx, *perm, "once")
			if !errors.Is(err, agent.ErrNotFound) {
				t.Fatalf("second resolve err = %v", err)
			}
		})
	}
}

func TestAskUserQuestionFormFlow(t *testing.T) {
	controlFile := filepath.Join(t.TempDir(), "control")
	t.Setenv("FAKE_CLAUDE_CONTROL_FILE", controlFile)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	c, ctx, _ := newFakeClient(t, "question", Config{})
	events := c.Stream(ctx)
	session, err := c.CreateSession(ctx, "ask", t.TempDir())
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := c.Prompt(ctx, session, "ask me"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	got := collectUntil(t, events, agent.EventQuestion)
	var form *agent.Form
	for _, ev := range got {
		if ev.Type == agent.EventQuestion && ev.Form != nil {
			form = ev.Form
		}
	}
	if form == nil || form.ID != "req_ask_1" || form.SessionID != session.ID || form.CallID != "call_ask_1" {
		t.Fatalf("question form = %+v", form)
	}
	if form.Title != "需要确认" || len(form.Fields) != 2 {
		t.Fatalf("form title/fields = %q %d", form.Title, len(form.Fields))
	}
	f0, f1 := form.Fields[0], form.Fields[1]
	if f0.Key != "q0" || f0.Title != "Which fruit?" || f0.Type != "string" || !f0.Required || len(f0.Options) != 2 ||
		f0.Options[0].Value != "Apple" || f0.Options[0].Label != "Apple" || !strings.Contains(f0.Description, "Red fruit") {
		t.Fatalf("field 0 = %+v", f0)
	}
	if f1.Key != "q1" || f1.Title != "Which colors?" || f1.Type != "multiselect" || !f1.Required || len(f1.Options) != 2 {
		t.Fatalf("field 1 = %+v", f1)
	}
	forms, err := c.PendingForms(ctx, session.ID)
	if err != nil || len(forms) != 1 || forms[0].ID != "req_ask_1" {
		t.Fatalf("pending forms = %+v err=%v", forms, err)
	}
	if err := c.ReplyForm(ctx, session.ID, "missing", nil); !errors.Is(err, agent.ErrNotFound) {
		t.Fatalf("missing form err = %v", err)
	}
	answer := map[string]any{"q0": "Apple", "q1": []string{"Red", "Blue"}}
	if err := c.ReplyForm(ctx, session.ID, form.ID, answer); err != nil {
		t.Fatalf("reply form: %v", err)
	}
	resp := readFakeControlResponse(t, controlFile)
	if resp.Response.RequestID != "req_ask_1" || resp.Response.Response.Behavior != "allow" {
		t.Fatalf("control response = %+v", resp)
	}
	answers, ok := resp.Response.Response.UpdatedInput["answers"].(map[string]any)
	if !ok {
		t.Fatalf("updatedInput answers = %+v", resp.Response.Response.UpdatedInput)
	}
	if answers["Which fruit?"] != "Apple" || answers["Which colors?"] != "Red, Blue" {
		t.Fatalf("answers = %+v", answers)
	}
	if _, ok := resp.Response.Response.UpdatedInput["questions"]; !ok {
		t.Fatalf("updatedInput lost questions: %+v", resp.Response.Response.UpdatedInput)
	}
	rest := collectUntil(t, events, agent.EventIdle)
	for _, ev := range rest {
		if ev.Type == agent.EventRunError {
			t.Fatalf("unexpected run error: %+v", ev)
		}
	}
	forms, err = c.PendingForms(ctx, session.ID)
	if err != nil || len(forms) != 0 {
		t.Fatalf("pending forms after reply = %+v err=%v", forms, err)
	}
}

func TestListProvidersDiscoversCLIModels(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	c, ctx, _ := newFakeClient(t, "models", Config{})
	c.recordModel("claude-sonnet-4-5", 200000)
	providers, err := c.ListProviders(ctx)
	if err != nil || len(providers) != 1 {
		t.Fatalf("providers = %+v err=%v", providers, err)
	}
	if providers[0].ID != providerID || providers[0].Name != "Anthropic" {
		t.Fatalf("provider = %+v", providers[0])
	}
	models := providers[0].Models
	if len(models) != 2 || models[0].ID != "claude-haiku-4-5" || models[1].ID != "claude-sonnet-4-5" {
		t.Fatalf("models = %+v", models)
	}
	if models[1].Name != "claude-sonnet-4-5" || models[1].ContextLimit != 200000 {
		t.Fatalf("sonnet model = %+v", models[1])
	}
	if models[0].Name != "Haiku" {
		t.Fatalf("haiku model = %+v", models[0])
	}
	// The catalog is cached, so a second call still returns the same list.
	again, err := c.ListProviders(ctx)
	if err != nil || len(again) != 1 || len(again[0].Models) != 2 {
		t.Fatalf("second providers = %+v err=%v", again, err)
	}
}

func TestPromptMultiCallContextAndPricing(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	c, ctx, _ := newFakeClient(t, "multi", Config{
		ModelPricing: map[string]ModelPricing{
			"deepseek-flash": {Input: 0.15, Output: 0.6, CacheRead: 0.003, CacheWrite: 0.15},
		},
	})
	events := c.Stream(ctx)
	session, err := c.CreateSession(ctx, "multi", t.TempDir())
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := c.Prompt(ctx, session, "run echo"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	got := collectUntil(t, events, agent.EventIdle)

	wantCost := (1100*0.15 + 70*0.6 + 1000*0.003) / 1e6
	var lastStep agent.Event
	var sawUsage bool
	for _, ev := range got {
		switch ev.Type {
		case agent.EventStepUsage:
			lastStep = ev
		case agent.EventUsage:
			sawUsage = true
			if diff := ev.Cost - wantCost; diff > 1e-12 || diff < -1e-12 {
				t.Fatalf("usage cost = %v, want %v", ev.Cost, wantCost)
			}
		}
	}
	if !sawUsage || lastStep.Type != agent.EventStepUsage {
		t.Fatalf("missing usage events: %+v", got)
	}
	// Two API calls summed by result.usage would be 2170; context must use
	// only the latest call (100 + 1000 + 20).
	if lastStep.Tokens.Total() != 1120 || lastStep.ContextLimit != 1000000 || lastStep.Model.ID != "deepseek-flash" {
		t.Fatalf("last step usage = %+v", lastStep)
	}
	usage, err := c.SessionInfo(ctx, session.ID)
	if err != nil {
		t.Fatalf("session info: %v", err)
	}
	if diff := usage.Cost - wantCost; diff > 1e-12 || diff < -1e-12 {
		t.Fatalf("session cost = %v, want %v", usage.Cost, wantCost)
	}
	if usage.Tokens.Total() != 2170 {
		t.Fatalf("session tokens = %+v", usage.Tokens)
	}
}

func TestAskUserQuestionCancel(t *testing.T) {
	controlFile := filepath.Join(t.TempDir(), "control")
	t.Setenv("FAKE_CLAUDE_CONTROL_FILE", controlFile)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	c, ctx, _ := newFakeClient(t, "question", Config{})
	events := c.Stream(ctx)
	session, _ := c.CreateSession(ctx, "ask", t.TempDir())
	if err := c.Prompt(ctx, session, "ask me"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	collectUntil(t, events, agent.EventQuestion)
	if err := c.CancelForm(ctx, session.ID, "req_ask_1"); err != nil {
		t.Fatalf("cancel form: %v", err)
	}
	resp := readFakeControlResponse(t, controlFile)
	if resp.Response.Response.Behavior != "deny" || strings.TrimSpace(resp.Response.Response.Message) == "" {
		t.Fatalf("cancel response = %+v", resp)
	}
	collectUntil(t, events, agent.EventIdle)
	if forms, err := c.PendingForms(ctx, session.ID); err != nil || len(forms) != 0 {
		t.Fatalf("pending forms = %+v err=%v", forms, err)
	}
}

func TestSteerAbsorbedIntoActiveTurn(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	steerFile := filepath.Join(t.TempDir(), "steer")
	t.Setenv("FAKE_CLAUDE_STEER_FILE", steerFile)
	c, ctx, _ := newFakeClient(t, "steer_absorbed", Config{})
	events := c.Stream(ctx)
	session, err := c.CreateSession(ctx, "steer", t.TempDir())
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := c.Prompt(ctx, session, "first"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	if err := c.Steer(ctx, session, "补充"); err != nil {
		t.Fatalf("steer: %v", err)
	}
	got := collectUntil(t, events, agent.EventIdle)
	var idles, delivered int
	for _, ev := range got {
		switch ev.Type {
		case agent.EventIdle:
			idles++
		case agent.EventSteerDelivered:
			delivered++
		}
	}
	if idles != 1 {
		t.Fatalf("idle count = %d, want 1; events=%+v", idles, got)
	}
	if delivered < 1 {
		t.Fatalf("steer delivered event missing; events=%+v", got)
	}
	raw, err := os.ReadFile(steerFile)
	if err != nil {
		t.Fatalf("read steer frame: %v", err)
	}
	var frame struct {
		Type    string `json:"type"`
		UUID    string `json:"uuid"`
		Message struct {
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatalf("steer frame json: %v (%q)", err, string(raw))
	}
	if frame.Type != "user" || frame.UUID == "" || frame.Message.Role != "user" ||
		len(frame.Message.Content) != 1 || frame.Message.Content[0].Text != "补充" {
		t.Fatalf("steer frame = %+v", frame)
	}
}

func TestSteerQueuedTurnSharesRun(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	steerFile := filepath.Join(t.TempDir(), "steer")
	t.Setenv("FAKE_CLAUDE_STEER_FILE", steerFile)
	c, ctx, _ := newFakeClient(t, "steer_queued", Config{})
	events := c.Stream(ctx)
	session, err := c.CreateSession(ctx, "steer", t.TempDir())
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := c.Prompt(ctx, session, "first"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	if err := c.Steer(ctx, session, "补充"); err != nil {
		t.Fatalf("steer: %v", err)
	}
	got := collectUntil(t, events, agent.EventIdle)
	var idles, delivered int
	var first, second bool
	for _, ev := range got {
		switch ev.Type {
		case agent.EventIdle:
			idles++
		case agent.EventSteerDelivered:
			delivered++
		case agent.EventText:
			if strings.Contains(ev.Text, "first") {
				first = true
			}
			if strings.Contains(ev.Text, "second") {
				second = true
			}
		}
	}
	if idles != 1 {
		t.Fatalf("idle count = %d, want 1; events=%+v", idles, got)
	}
	if delivered != 1 {
		t.Fatalf("steer delivered count = %d, want 1; events=%+v", delivered, got)
	}
	if !first || !second {
		t.Fatalf("texts first=%v second=%v; events=%+v", first, second, got)
	}
	if _, err := os.Stat(steerFile); err != nil {
		t.Fatalf("steer frame was not written: %v", err)
	}
}

func TestSteerRequiresActiveTurn(t *testing.T) {
	c := New(Config{})
	err := c.Steer(context.Background(), agent.Session{ID: "missing"}, "补充")
	if !errors.Is(err, agent.ErrNoActiveTurn) {
		t.Fatalf("steer error = %v, want ErrNoActiveTurn", err)
	}
}

func TestPromptInjectsMCPConfigPerTask(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args")
	t.Setenv("FAKE_CLAUDE_ARGS_FILE", argsFile)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	var builtFor []string
	c, ctx, _ := newFakeClient(t, "text", Config{MCPConfig: func(taskID string) (string, error) {
		builtFor = append(builtFor, taskID)
		return `{"mcpServers":{"workbench":{"command":"/usr/local/bin/workbench","args":["mcp-serve","--addr","127.0.0.1:8090"],"env":{"WORKBENCH_MCP_TOKEN":"tok","WORKBENCH_TASK_ID":"` + taskID + `"}}}}`, nil
	}})
	events := c.Stream(ctx)
	for _, taskID := range []string{"7", "8"} {
		sess, err := c.CreateSession(ctx, "hello", t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		sess.TaskID = taskID
		if err := c.Prompt(ctx, sess, "hi"); err != nil {
			t.Fatal(err)
		}
		collectUntil(t, events, agent.EventIdle)
		raw, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatal(err)
		}
		want := `{"mcpServers":{"workbench":{"command":"/usr/local/bin/workbench","args":["mcp-serve","--addr","127.0.0.1:8090"],"env":{"WORKBENCH_MCP_TOKEN":"tok","WORKBENCH_TASK_ID":"` + taskID + `"}}}}`
		if !containsPair(strings.Split(string(raw), "\n"), "--mcp-config", want) {
			t.Fatalf("task %s args missing mcp config: %s", taskID, raw)
		}
	}
	if strings.Join(builtFor, ",") != "7,8" {
		t.Fatalf("MCP config built for %v, want [7 8]", builtFor)
	}
}

func TestPromptFailsWhenMCPConfigBuildFails(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	c, ctx, _ := newFakeClient(t, "text", Config{MCPConfig: func(string) (string, error) {
		return "", errors.New("encode failed")
	}})
	events := c.Stream(ctx)
	sess, err := c.CreateSession(ctx, "hello", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sess.TaskID = "7"
	if err := c.Prompt(ctx, sess, "hi"); err == nil || !strings.Contains(err.Error(), "encode failed") {
		t.Fatalf("Prompt error = %v", err)
	}
	_ = events
}
