package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const maxResponseBytes = 64 << 10

// TaskIDHeader identifies the calling task to the control plane. mcp-serve
// sets it from WORKBENCH_TASK_ID injected by the kernel launch.
const TaskIDHeader = "X-Workbench-Task-ID"

type ListArgs struct {
	State           string
	Query           string
	Limit           int
	IncludeArchived bool
	IncludeSelf     bool
}

// API is the control-plane surface used by the MCP stdio front-end. Every
// method returns the raw JSON response so it can be passed to the kernel
// without re-encoding; the implementation never reads the database.
type API interface {
	ListTasks(ctx context.Context, args ListArgs) (json.RawMessage, error)
	TaskDetail(ctx context.Context, taskID string) (json.RawMessage, error)
	SendToTask(ctx context.Context, taskID, text string) (json.RawMessage, error)
	StopTask(ctx context.Context, taskID string) (json.RawMessage, error)
	ArchiveTask(ctx context.Context, taskID string) (json.RawMessage, error)
}

// RemoteError is a non-2xx control-plane response.
type RemoteError struct {
	Status  int
	Code    string
	Message string
}

func (e *RemoteError) Error() string {
	if e.Code != "" {
		if e.Message != "" {
			return e.Code + ": " + e.Message
		}
		return e.Code
	}
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("control plane returned HTTP %d", e.Status)
}

type HTTPClient struct {
	baseURL string
	token   string
	taskID  string
	http    *http.Client
}

func NewHTTPClient(baseURL, token, taskID string, httpClient *http.Client) *HTTPClient {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	return &HTTPClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		taskID:  strings.TrimSpace(taskID),
		http:    httpClient,
	}
}

func (c *HTTPClient) ListTasks(ctx context.Context, args ListArgs) (json.RawMessage, error) {
	q := url.Values{}
	if args.State != "" {
		q.Set("state", args.State)
	}
	if args.Query != "" {
		q.Set("query", args.Query)
	}
	if args.Limit > 0 {
		q.Set("limit", strconv.Itoa(args.Limit))
	}
	if args.IncludeArchived {
		q.Set("include_archived", "true")
	}
	if args.IncludeSelf {
		q.Set("include_self", "true")
	}
	return c.do(ctx, http.MethodGet, "/api/v1/tasks", q, nil)
}

func (c *HTTPClient) TaskDetail(ctx context.Context, taskID string) (json.RawMessage, error) {
	return c.do(ctx, http.MethodGet, taskPath(taskID), nil, nil)
}

func (c *HTTPClient) SendToTask(ctx context.Context, taskID, text string) (json.RawMessage, error) {
	return c.do(ctx, http.MethodPost, taskPath(taskID)+"/prompt", nil, map[string]string{"text": text})
}

func (c *HTTPClient) StopTask(ctx context.Context, taskID string) (json.RawMessage, error) {
	return c.do(ctx, http.MethodPost, taskPath(taskID)+"/stop", nil, nil)
}

func (c *HTTPClient) ArchiveTask(ctx context.Context, taskID string) (json.RawMessage, error) {
	return c.do(ctx, http.MethodPost, taskPath(taskID)+"/archive", nil, nil)
}

func taskPath(taskID string) string {
	return "/api/v1/tasks/" + url.PathEscape(taskID)
}

func (c *HTTPClient) do(ctx context.Context, method, path string, query url.Values, body any) (json.RawMessage, error) {
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	if c.taskID != "" {
		req.Header.Set(TaskIDHeader, c.taskID)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read control plane response: %w", err)
	}
	if len(data) > maxResponseBytes {
		return nil, fmt.Errorf("control plane response exceeds %d bytes", maxResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var payload struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &payload)
		msg := payload.Error
		if msg == "" {
			msg = strings.TrimSpace(string(data))
		}
		return nil, &RemoteError{Status: resp.StatusCode, Code: payload.Code, Message: msg}
	}
	return json.RawMessage(bytes.TrimSpace(data)), nil
}
