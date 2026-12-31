package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"
)

const (
	maxToolBytes    = 4096
	maxRequestBytes = 1 << 20
	defaultProtocol = "2024-11-05"
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError"`
}

type toolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// Run serves line-delimited MCP JSON-RPC on in/out until EOF or ctx ends.
// stdout is reserved for protocol messages; logs go through log (stderr in
// the mcp-serve subcommand).
func Run(ctx context.Context, in io.Reader, out io.Writer, api API, log *slog.Logger) error {
	if log == nil {
		log = slog.Default()
	}
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), maxRequestBytes)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			if writeErr := writeJSONLine(out, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error"}}); writeErr != nil {
				return writeErr
			}
			continue
		}
		if len(req.ID) == 0 || string(req.ID) == "null" {
			// Notifications never receive a response.
			continue
		}
		resp := handleRequest(ctx, req, api, log)
		if err := writeJSONLine(out, resp); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return ctx.Err()
}

func writeJSONLine(w io.Writer, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	_, err = w.Write(raw)
	return err
}

func handleRequest(ctx context.Context, req rpcRequest, api API, log *slog.Logger) rpcResponse {
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &params)
		version := strings.TrimSpace(params.ProtocolVersion)
		if version == "" {
			version = defaultProtocol
		}
		resp.Result = map[string]any{
			"protocolVersion": version,
			"capabilities": map[string]any{
				"tools": map[string]any{},
			},
			"serverInfo": map[string]any{"name": "workbench", "version": "dev"},
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": toolDefinitions()}
	case "tools/call":
		resp.Result = handleToolCall(ctx, req.Params, api, log)
	default:
		resp.Error = &rpcError{Code: -32601, Message: "method not found"}
	}
	return resp
}

func toolDefinitions() []toolDef {
	taskIDProperty := map[string]any{
		"type":        "string",
		"description": "task_id returned by list_tasks",
	}
	return []toolDef{
		{
			Name: "list_tasks",
			Description: "List workbench tasks. Call ONLY when the user explicitly asks about current task status; " +
				"never poll. Only active or recently active tasks are returned by default; the calling task is excluded unless include_self=true.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"state": map[string]any{
						"type":        "string",
						"enum":        []string{"active", "all"},
						"description": "active (default) excludes silent tasks older than 24h; all includes every non-archived task",
					},
					"query": map[string]any{
						"type":        "string",
						"description": "case-insensitive substring filter on task title",
					},
					"limit": map[string]any{
						"type":        "integer",
						"minimum":     1,
						"maximum":     50,
						"description": "maximum tasks to return (default 20)",
					},
					"include_archived": map[string]any{
						"type":        "boolean",
						"description": "include archived tasks (default false)",
					},
					"include_self": map[string]any{
						"type":        "boolean",
						"description": "include the calling task itself with is_self=true (default false)",
					},
				},
			},
		},
		{
			Name:        "task_detail",
			Description: "Show what one task is doing now: status, recent tool calls and the latest tool-output tail. Never returns assistant prose.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"task_id": taskIDProperty},
				"required":   []string{"task_id"},
			},
		},
		{
			Name: "send_to_task",
			Description: "Send a message to another task through the normal prompt queue (busy tasks enqueue; " +
				"queue cap 20; /stop clears queue). The calling task cannot send to itself. Use for follow-up instructions or asking a task to report back.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task_id": taskIDProperty,
					"text":    map[string]any{"type": "string", "minLength": 1},
				},
				"required": []string{"task_id", "text"},
			},
		},
		{
			Name:        "stop_task",
			Description: "Stop another task through the normal stop path. Success requires kernel confirmation; unconfirmed aborts fail.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"task_id": taskIDProperty},
				"required":   []string{"task_id"},
			},
		},
		{
			Name:        "archive_task",
			Description: "Archive a task so it disappears from the default list. Tasks with an active run or queue are rejected.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"task_id": taskIDProperty},
				"required":   []string{"task_id"},
			},
		},
	}
}

type callParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

func handleToolCall(ctx context.Context, rawParams json.RawMessage, api API, log *slog.Logger) toolResult {
	var params callParams
	if err := json.Unmarshal(rawParams, &params); err != nil {
		return toolError("invalid tool call params: " + err.Error())
	}
	start := time.Now()
	raw, err := dispatchTool(ctx, params.Name, params.Arguments, api)
	bytesOut := len(raw)
	ok := err == nil
	if err != nil {
		bytesOut = len(err.Error())
	}
	log.Info("mcp tool call", "tool", params.Name, "duration_ms", time.Since(start).Milliseconds(), "bytes", bytesOut, "ok", ok)
	if err != nil {
		return toolError(err.Error())
	}
	if len(raw) > maxToolBytes {
		return toolError(fmt.Sprintf("response exceeds %d byte budget", maxToolBytes))
	}
	return toolResult{
		Content: []toolContent{{Type: "text", Text: string(raw)}},
	}
}

func dispatchTool(ctx context.Context, name string, rawArgs json.RawMessage, api API) (json.RawMessage, error) {
	switch name {
	case "list_tasks":
		var args struct {
			State           string `json:"state"`
			Query           string `json:"query"`
			Limit           int    `json:"limit"`
			IncludeArchived bool   `json:"include_archived"`
			IncludeSelf     bool   `json:"include_self"`
		}
		if err := decodeArgs(rawArgs, &args); err != nil {
			return nil, err
		}
		if args.State != "" && args.State != "active" && args.State != "all" {
			return nil, errors.New("state must be active or all")
		}
		if args.Limit < 0 || args.Limit > 50 {
			return nil, errors.New("limit must be between 1 and 50")
		}
		return api.ListTasks(ctx, ListArgs{State: args.State, Query: args.Query, Limit: args.Limit, IncludeArchived: args.IncludeArchived, IncludeSelf: args.IncludeSelf})
	case "task_detail":
		id, err := requiredTaskID(rawArgs)
		if err != nil {
			return nil, err
		}
		return api.TaskDetail(ctx, id)
	case "send_to_task":
		var args struct {
			TaskID string `json:"task_id"`
			Text   string `json:"text"`
		}
		if err := decodeArgs(rawArgs, &args); err != nil {
			return nil, err
		}
		if strings.TrimSpace(args.TaskID) == "" {
			return nil, errors.New("task_id is required")
		}
		if strings.TrimSpace(args.Text) == "" {
			return nil, errors.New("text is required")
		}
		return api.SendToTask(ctx, strings.TrimSpace(args.TaskID), args.Text)
	case "stop_task":
		id, err := requiredTaskID(rawArgs)
		if err != nil {
			return nil, err
		}
		return api.StopTask(ctx, id)
	case "archive_task":
		id, err := requiredTaskID(rawArgs)
		if err != nil {
			return nil, err
		}
		return api.ArchiveTask(ctx, id)
	default:
		return nil, fmt.Errorf("unknown tool %q", name)
	}
}

func requiredTaskID(rawArgs json.RawMessage) (string, error) {
	var args struct {
		TaskID string `json:"task_id"`
	}
	if err := decodeArgs(rawArgs, &args); err != nil {
		return "", err
	}
	id := strings.TrimSpace(args.TaskID)
	if id == "" {
		return "", errors.New("task_id is required")
	}
	return id, nil
}

func decodeArgs(raw json.RawMessage, dst any) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		raw = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

func toolError(msg string) toolResult {
	return toolResult{
		Content: []toolContent{{Type: "text", Text: msg}},
		IsError: true,
	}
}
