package claudecode

import (
	"context"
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
	input, _ := io.ReadAll(os.Stdin)
	if p := os.Getenv("FAKE_CLAUDE_STDIN_FILE"); p != "" {
		_ = os.WriteFile(p, input, 0o600)
	}
	switch os.Getenv("FAKE_CLAUDE_SCENARIO") {
	case "text":
		writeLines(fakeTextLines)
	case "tool":
		writeLines(fakeToolLines)
	case "error":
		writeLines(fakeErrorLines)
	case "compact":
		writeLines(fakeCompactLines)
	case "compact_fail":
		writeLines(fakeCompactFailLines)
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
		!containsPair(args, "--model", "claude-sonnet-4-5") ||
		!containsPair(args, "--permission-mode", "acceptEdits") ||
		!containsPair(args, "--allowedTools", "Bash,Read") ||
		!containsPair(args, "--session-id", session.ID) {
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
	if string(rawStdin) != "hello prompt" {
		t.Fatalf("stdin = %q", string(rawStdin))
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

func TestUnsupportedCapabilities(t *testing.T) {
	c := New(Config{})
	if _, err := c.PendingForms(context.Background(), "ses_1"); !errors.Is(err, agent.ErrFormUnsupported) {
		t.Fatalf("pending forms err = %v", err)
	}
	if err := c.ReplyForm(context.Background(), "ses_1", "f1", nil); !errors.Is(err, agent.ErrFormUnsupported) {
		t.Fatalf("reply form err = %v", err)
	}
	if err := c.CancelForm(context.Background(), "ses_1", "f1"); !errors.Is(err, agent.ErrFormUnsupported) {
		t.Fatalf("cancel form err = %v", err)
	}
	if err := c.ResolvePermission(context.Background(), agent.Permission{ID: "p1"}, "once"); err == nil {
		t.Fatal("expected ResolvePermission to be unsupported")
	}
}
