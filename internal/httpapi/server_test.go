package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ayxworxfr/coding-agent-workbench/internal/service"
)

type fakeTaskController struct {
	mu         sync.Mutex
	listFilter service.TaskFilter
	detailID   string
	sendID     string
	sendText   string
	stopID     string
	archiveID  string
	err        error
	listResult service.TaskList
	detailRes  service.TaskDetail
	sendRes    service.SendResult
	stopRes    service.StopResult
	archiveRes service.ArchiveResult
	listCalls  int
}

func (f *fakeTaskController) ListTasks(_ context.Context, filter service.TaskFilter) (service.TaskList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listCalls++
	f.listFilter = filter
	return f.listResult, f.err
}

func (f *fakeTaskController) GetTaskDetail(_ context.Context, taskID string) (service.TaskDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.detailID = taskID
	return f.detailRes, f.err
}

func (f *fakeTaskController) SendToTask(_ context.Context, taskID, text string) (service.SendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendID = taskID
	f.sendText = text
	return f.sendRes, f.err
}

func (f *fakeTaskController) StopTask(_ context.Context, taskID string) (service.StopResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopID = taskID
	return f.stopRes, f.err
}

func (f *fakeTaskController) ArchiveTask(_ context.Context, taskID string) (service.ArchiveResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.archiveID = taskID
	return f.archiveRes, f.err
}

func newTaskTestServer(t *testing.T, ctrl *fakeTaskController, token string) *Server {
	t.Helper()
	return New("127.0.0.1:0", slog.New(slog.NewTextHandler(io.Discard, nil)), nil, nil, ctrl, token)
}

func doTaskRequest(t *testing.T, srv *Server, method, path, body, token string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	srv.srv.Handler.ServeHTTP(rec, req)
	return rec
}

func decodeErrorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var payload struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	return payload.Code
}

func TestTasksRequireBearerToken(t *testing.T) {
	ctrl := &fakeTaskController{listResult: service.TaskList{Tasks: []service.TaskSummary{}}}
	srv := newTaskTestServer(t, ctrl, "tok")

	if rec := doTaskRequest(t, srv, http.MethodGet, "/api/v1/tasks", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d", rec.Code)
	}
	if rec := doTaskRequest(t, srv, http.MethodGet, "/api/v1/tasks", "", "wrong"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token status = %d", rec.Code)
	}
	if ctrl.listCalls != 0 {
		t.Fatalf("controller called without auth: %d", ctrl.listCalls)
	}
	if rec := doTaskRequest(t, srv, http.MethodGet, "/api/v1/tasks", "", "tok"); rec.Code != http.StatusOK {
		t.Fatalf("valid token status = %d body=%s", rec.Code, rec.Body.String())
	}
	if ctrl.listCalls != 1 {
		t.Fatalf("controller calls = %d", ctrl.listCalls)
	}
	if rec := doTaskRequest(t, srv, http.MethodGet, "/healthz", "", ""); rec.Code != http.StatusOK {
		t.Fatalf("healthz status = %d", rec.Code)
	}
}

func TestTasksListParamsAndResponse(t *testing.T) {
	ctrl := &fakeTaskController{listResult: service.TaskList{
		Tasks:   []service.TaskSummary{{TaskID: "7", Title: "修 queue"}},
		HasMore: true,
	}}
	srv := newTaskTestServer(t, ctrl, "tok")
	rec := doTaskRequest(t, srv, http.MethodGet, "/api/v1/tasks?state=all&query=queue&limit=5&include_archived=true", "", "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if ctrl.listFilter != (service.TaskFilter{State: "all", Query: "queue", Limit: 5, IncludeArchived: true}) {
		t.Fatalf("filter = %+v", ctrl.listFilter)
	}
	var payload service.TaskList
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Tasks) != 1 || payload.Tasks[0].TaskID != "7" || !payload.HasMore {
		t.Fatalf("payload = %+v", payload)
	}
}

func TestTasksDetailNotFoundAndPromptValidation(t *testing.T) {
	ctrl := &fakeTaskController{err: service.ErrTaskNotFound}
	srv := newTaskTestServer(t, ctrl, "tok")
	rec := doTaskRequest(t, srv, http.MethodGet, "/api/v1/tasks/99", "", "tok")
	if rec.Code != http.StatusNotFound || decodeErrorCode(t, rec) != "not_found" {
		t.Fatalf("detail missing = %d %s", rec.Code, rec.Body.String())
	}
	for _, path := range []string{"/api/v1/tasks?limit=x", "/api/v1/tasks?limit=0", "/api/v1/tasks?state=bad", "/api/v1/tasks?include_archived=maybe"} {
		rec = doTaskRequest(t, srv, http.MethodGet, path, "", "tok")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d body=%s", path, rec.Code, rec.Body.String())
		}
	}
	rec = doTaskRequest(t, srv, http.MethodPost, "/api/v1/tasks/7/prompt", `{"text":"  "}`, "tok")
	if rec.Code != http.StatusBadRequest || decodeErrorCode(t, rec) != "bad_request" {
		t.Fatalf("empty prompt = %d %s", rec.Code, rec.Body.String())
	}
}

func TestTasksErrorStatusMapping(t *testing.T) {
	cases := []struct {
		name   string
		method string
		path   string
		body   string
		err    error
		status int
		code   string
	}{
		{"archived", http.MethodPost, "/api/v1/tasks/7/prompt", `{"text":"hi"}`, service.ErrTaskArchived, http.StatusGone, "archived"},
		{"unreachable", http.MethodPost, "/api/v1/tasks/7/prompt", `{"text":"hi"}`, service.ErrTaskUnreachable, http.StatusGone, "unreachable"},
		{"queue full", http.MethodPost, "/api/v1/tasks/7/prompt", `{"text":"hi"}`, service.ErrTaskQueueFull, http.StatusConflict, "queue_full"},
		{"compacting", http.MethodPost, "/api/v1/tasks/7/prompt", `{"text":"hi"}`, service.ErrTaskCompacting, http.StatusServiceUnavailable, "compacting"},
		{"busy", http.MethodPost, "/api/v1/tasks/7/archive", "", service.ErrTaskBusy, http.StatusConflict, "busy"},
		{"stop unconfirmed", http.MethodPost, "/api/v1/tasks/7/stop", "", service.ErrTaskStopUnconfirmed, http.StatusConflict, "stop_unconfirmed"},
		{"internal", http.MethodGet, "/api/v1/tasks", "", errors.New("boom"), http.StatusInternalServerError, "internal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := &fakeTaskController{err: tc.err}
			srv := newTaskTestServer(t, ctrl, "tok")
			rec := doTaskRequest(t, srv, tc.method, tc.path, tc.body, "tok")
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d body=%s", rec.Code, tc.status, rec.Body.String())
			}
			if code := decodeErrorCode(t, rec); code != tc.code {
				t.Fatalf("code = %q, want %q", code, tc.code)
			}
		})
	}
}

func TestTasksArchiveRoute(t *testing.T) {
	ctrl := &fakeTaskController{archiveRes: service.ArchiveResult{TaskID: "7", Archived: true}}
	srv := newTaskTestServer(t, ctrl, "tok")
	rec := doTaskRequest(t, srv, http.MethodPost, "/api/v1/tasks/7/archive", "", "tok")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if ctrl.archiveID != "7" {
		t.Fatalf("archive id = %q", ctrl.archiveID)
	}
	var res service.ArchiveResult
	if err := json.Unmarshal(bytes.TrimSpace(rec.Body.Bytes()), &res); err != nil || !res.Archived {
		t.Fatalf("response = %s err=%v", rec.Body.String(), err)
	}
}

func TestTasksSendAndStopPassIDs(t *testing.T) {
	ctrl := &fakeTaskController{
		sendRes: service.SendResult{TaskID: "7", Queued: 2, RunStatus: "running"},
		stopRes: service.StopResult{TaskID: "7", Stopped: true, KernelConfirmed: true, Cleared: 1},
	}
	srv := newTaskTestServer(t, ctrl, "tok")
	rec := doTaskRequest(t, srv, http.MethodPost, "/api/v1/tasks/7/prompt", `{"text":"hello"}`, "tok")
	if rec.Code != http.StatusOK || ctrl.sendID != "7" || ctrl.sendText != "hello" {
		t.Fatalf("send = %d id=%q text=%q body=%s", rec.Code, ctrl.sendID, ctrl.sendText, rec.Body.String())
	}
	rec = doTaskRequest(t, srv, http.MethodPost, "/api/v1/tasks/7/stop", "", "tok")
	if rec.Code != http.StatusOK || ctrl.stopID != "7" {
		t.Fatalf("stop = %d id=%q body=%s", rec.Code, ctrl.stopID, rec.Body.String())
	}
}
