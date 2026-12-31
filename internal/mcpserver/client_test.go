package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTPClientMapsStatusAndBearer(t *testing.T) {
	var gotAuth, gotTaskID, gotMethod, gotPath, gotQuery, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotTaskID = r.Header.Get(TaskIDHeader)
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		if strings.HasSuffix(r.URL.Path, "/prompt") {
			if r.URL.Path == "/api/v1/tasks/8/prompt" {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"code":"queue_full","error":"full"}`))
				return
			}
			_, _ = w.Write([]byte(`{"task_id":"7","queued":1,"run_status":"running"}`))
			return
		}
		_, _ = w.Write([]byte(`{"tasks":[],"has_more":false}`))
	}))
	defer srv.Close()
	c := NewHTTPClient(srv.URL, "tok", "42", srv.Client())

	raw, err := c.ListTasks(context.Background(), ListArgs{State: "all", Query: "q", Limit: 5, IncludeArchived: true, IncludeSelf: true})
	if err != nil || !strings.Contains(string(raw), "tasks") {
		t.Fatalf("list raw=%s err=%v", raw, err)
	}
	if gotAuth != "Bearer tok" || gotTaskID != "42" || gotMethod != http.MethodGet || gotPath != "/api/v1/tasks" {
		t.Fatalf("request auth=%q task=%q method=%q path=%q", gotAuth, gotTaskID, gotMethod, gotPath)
	}
	if gotQuery != "include_archived=true&include_self=true&limit=5&query=q&state=all" {
		t.Fatalf("query = %q", gotQuery)
	}

	raw, err = c.SendToTask(context.Background(), "7", "hi")
	if err != nil || !strings.Contains(string(raw), `"queued":1`) {
		t.Fatalf("send raw=%s err=%v", raw, err)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/v1/tasks/7/prompt" || gotBody != `{"text":"hi"}` {
		t.Fatalf("send method=%q path=%q body=%q", gotMethod, gotPath, gotBody)
	}

	_, err = c.SendToTask(context.Background(), "8", "hi")
	var re *RemoteError
	if !errors.As(err, &re) || re.Status != http.StatusConflict || re.Code != "queue_full" || !strings.Contains(err.Error(), "queue_full") {
		t.Fatalf("remote error = %#v", err)
	}
}

func TestHTTPClientArchiveAndStop(t *testing.T) {
	type call struct{ method, path string }
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, call{r.Method, r.URL.Path})
		_, _ = w.Write([]byte(`{"task_id":"7","archived":true}`))
	}))
	defer srv.Close()
	c := NewHTTPClient(srv.URL, "tok", "42", srv.Client())
	if _, err := c.TaskDetail(context.Background(), "7"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.StopTask(context.Background(), "7"); err != nil {
		t.Fatal(err)
	}
	raw, err := c.ArchiveTask(context.Background(), "7")
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed["archived"] != true {
		t.Fatalf("archive raw=%s err=%v", raw, err)
	}
	want := []call{{http.MethodGet, "/api/v1/tasks/7"}, {http.MethodPost, "/api/v1/tasks/7/stop"}, {http.MethodPost, "/api/v1/tasks/7/archive"}}
	if len(calls) != len(want) {
		t.Fatalf("calls = %+v", calls)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("call %d = %+v, want %+v", i, calls[i], want[i])
		}
	}
}

func TestHTTPClientTrimsTrailingNewline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("{\"tasks\":[]}\n"))
	}))
	defer srv.Close()
	c := NewHTTPClient(srv.URL, "tok", "42", srv.Client())
	raw, err := c.ListTasks(context.Background(), ListArgs{})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"tasks":[]}` {
		t.Fatalf("raw = %q", raw)
	}
}
