package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
)

type fakeAPI struct {
	listArgs  ListArgs
	detailID  string
	sendID    string
	sendText  string
	stopID    string
	archiveID string
	raw       json.RawMessage
	err       error
	calls     int
}

func (f *fakeAPI) record() (json.RawMessage, error) {
	f.calls++
	if f.raw == nil {
		f.raw = json.RawMessage(`{"ok":true}`)
	}
	return f.raw, f.err
}

func (f *fakeAPI) ListTasks(_ context.Context, args ListArgs) (json.RawMessage, error) {
	f.listArgs = args
	return f.record()
}

func (f *fakeAPI) TaskDetail(_ context.Context, taskID string) (json.RawMessage, error) {
	f.detailID = taskID
	return f.record()
}

func (f *fakeAPI) SendToTask(_ context.Context, taskID, text string) (json.RawMessage, error) {
	f.sendID = taskID
	f.sendText = text
	return f.record()
}

func (f *fakeAPI) StopTask(_ context.Context, taskID string) (json.RawMessage, error) {
	f.stopID = taskID
	return f.record()
}

func (f *fakeAPI) ArchiveTask(_ context.Context, taskID string) (json.RawMessage, error) {
	f.archiveID = taskID
	return f.record()
}

func runLines(t *testing.T, api API, log *slog.Logger, lines ...string) []map[string]any {
	t.Helper()
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	var out bytes.Buffer
	if err := Run(context.Background(), strings.NewReader(strings.Join(lines, "\n")+"\n"), &out, api, log); err != nil {
		t.Fatalf("Run: %v", err)
	}
	var responses []map[string]any
	scanner := bufio.NewScanner(strings.NewReader(out.String()))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var msg map[string]any
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			t.Fatalf("bad response line %q: %v", line, err)
		}
		responses = append(responses, msg)
	}
	return responses
}

func TestRunInitializeAndToolsList(t *testing.T) {
	responses := runLines(t, &fakeAPI{}, nil,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
	)
	if len(responses) != 2 {
		t.Fatalf("responses = %d: %+v", len(responses), responses)
	}
	initResult, _ := responses[0]["result"].(map[string]any)
	if initResult["protocolVersion"] != "2024-11-05" {
		t.Fatalf("initialize = %+v", responses[0])
	}
	listResult, _ := responses[1]["result"].(map[string]any)
	tools, _ := listResult["tools"].([]any)
	var names []string
	for _, raw := range tools {
		tool, _ := raw.(map[string]any)
		name, _ := tool["name"].(string)
		names = append(names, name)
	}
	want := map[string]bool{"list_tasks": true, "task_detail": true, "send_to_task": true, "stop_task": true, "archive_task": true}
	if len(names) != len(want) {
		t.Fatalf("tools = %v", names)
	}
	for _, name := range names {
		if !want[name] {
			t.Fatalf("unexpected tool %q", name)
		}
	}
}

func TestRunToolCallPassesArgumentsAndLogsWithoutText(t *testing.T) {
	api := &fakeAPI{raw: json.RawMessage(`{"task_id":"7","queued":1}`)}
	var logBuf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logBuf, nil))
	responses := runLines(t, api, log,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"send_to_task","arguments":{"task_id":"7","text":"秘密正文"}}}`,
	)
	if len(responses) != 1 {
		t.Fatalf("responses = %+v", responses)
	}
	result, _ := responses[0]["result"].(map[string]any)
	if result["isError"] != false {
		t.Fatalf("isError = %v", result["isError"])
	}
	content, _ := result["content"].([]any)
	first, _ := content[0].(map[string]any)
	if first["text"] != `{"task_id":"7","queued":1}` {
		t.Fatalf("content = %+v", first)
	}
	if api.sendID != "7" || api.sendText != "秘密正文" {
		t.Fatalf("api args id=%q text=%q", api.sendID, api.sendText)
	}
	if strings.Contains(logBuf.String(), "秘密正文") {
		t.Fatalf("log leaked message text: %s", logBuf.String())
	}
	if !strings.Contains(logBuf.String(), "send_to_task") {
		t.Fatalf("log missing tool name: %s", logBuf.String())
	}
}

func TestRunToolErrors(t *testing.T) {
	api := &fakeAPI{err: errors.New("queue_full: full")}
	responses := runLines(t, api, nil,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"nope","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"stop_task","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"send_to_task","arguments":{"task_id":"7","text":"  "}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"list_tasks","arguments":{"limit":99}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"list_tasks","arguments":{}}}`,
	)
	if len(responses) != 5 {
		t.Fatalf("responses = %d", len(responses))
	}
	for i := 0; i < 5; i++ {
		result, _ := responses[i]["result"].(map[string]any)
		if result["isError"] != true {
			t.Fatalf("response %d not tool error: %+v", i, responses[i])
		}
	}
	if api.calls != 1 {
		t.Fatalf("api calls = %d, want 1", api.calls)
	}
	result, _ := responses[4]["result"].(map[string]any)
	content, _ := result["content"].([]any)
	first, _ := content[0].(map[string]any)
	if !strings.Contains(first["text"].(string), "queue_full") {
		t.Fatalf("api error text = %v", first["text"])
	}
}

func TestRunRejectsOversizedResponse(t *testing.T) {
	api := &fakeAPI{raw: json.RawMessage(`"` + strings.Repeat("x", 5000) + `"`)}
	responses := runLines(t, api, nil,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_tasks","arguments":{}}}`,
	)
	result, _ := responses[0]["result"].(map[string]any)
	if result["isError"] != true {
		t.Fatalf("oversized response accepted: %+v", responses[0])
	}
	content, _ := result["content"].([]any)
	first, _ := content[0].(map[string]any)
	if !strings.Contains(first["text"].(string), "4096") {
		t.Fatalf("error text = %v", first["text"])
	}
}

func TestRunListTasksIncludeSelf(t *testing.T) {
	api := &fakeAPI{raw: json.RawMessage(`{"tasks":[],"has_more":false}`)}
	responses := runLines(t, api, nil,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_tasks","arguments":{"include_self":true}}}`,
	)
	if len(responses) != 1 {
		t.Fatalf("responses = %+v", responses)
	}
	result, _ := responses[0]["result"].(map[string]any)
	if result["isError"] != false {
		t.Fatalf("isError = %v", result["isError"])
	}
	if !api.listArgs.IncludeSelf {
		t.Fatalf("include_self not forwarded: %+v", api.listArgs)
	}
}
