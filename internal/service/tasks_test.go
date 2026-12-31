package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/config"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
	"github.com/ayxworxfr/coding-agent-workbench/internal/store"
)

func taskInbound(chat string) domain.Inbound {
	return domain.Inbound{
		Kind:      domain.InboundMessage,
		Platform:  domain.PlatformFeishu,
		EventID:   "evt-" + chat + "-" + time.Now().Format("150405.000000000"),
		UserID:    "ou_1",
		ChatID:    chat,
		MessageID: "msg_" + chat,
		Text:      "hello",
	}
}

func testTask(t *testing.T, svc *Service, ctx context.Context, chat string) *sessionState {
	t.Helper()
	sess, err := svc.sessionFor(ctx, taskInbound(chat))
	if err != nil {
		t.Fatalf("sessionFor(%s): %v", chat, err)
	}
	return sess
}

func newTaskTestServiceWithDB(t *testing.T) (*Service, *fakeAgent, *fakeChannel, context.Context, *sql.DB) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "wb.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		_ = st.Close()
		t.Fatalf("open raw db: %v", err)
	}
	cfg := config.Config{
		Workbench: config.Workbench{
			Workdir:         t.TempDir(),
			StreamInterval:  200 * time.Millisecond,
			ApprovalTimeout: 2 * time.Second,
			RunTimeout:      0,
		},
		Feishu:   config.Feishu{AllowedOpenIDs: []string{"ou_1"}},
		Telegram: config.Telegram{AllowedUserIDs: []int64{123}},
	}
	fa := &fakeAgent{stream: make(chan agent.Event, 32)}
	fc := &fakeChannel{platform: domain.PlatformFeishu}
	svc := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), st, fa, fc)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = raw.Close()
		_ = st.Close()
	})
	return svc, fa, fc, ctx, raw
}

func TestListTasksDefaultActiveAndPriority(t *testing.T) {
	svc, _, _, ctx, raw := newTaskTestServiceWithDB(t)
	now := time.Now()

	approval := testTask(t, svc, ctx, "chat_approval")
	failed := testTask(t, svc, ctx, "chat_failed")
	stalled := testTask(t, svc, ctx, "chat_stalled")
	running := testTask(t, svc, ctx, "chat_running")
	silent := testTask(t, svc, ctx, "chat_silent")

	for _, item := range []struct {
		sess  *sessionState
		title string
	}{
		{approval, "需要审批"},
		{failed, "失败任务"},
		{stalled, "修复 queue 反序"},
		{running, "运行中的任务"},
		{silent, "静默任务"},
	} {
		if err := svc.store.SetSessionTitle(ctx, item.sess.row.ID, item.title); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.Exec(`UPDATE sessions SET updated_at = ? WHERE id = ?`, now.Add(-48*time.Hour).Unix(), silent.row.ID); err != nil {
		t.Fatal(err)
	}

	svc.approvalsMu.Lock()
	svc.approvals["ap-1"] = &pendingApproval{id: "ap-1", session: approval}
	svc.approvalsMu.Unlock()

	if err := svc.store.CreateRun(ctx, store.Run{ID: "run-fail", SessionID: failed.row.ID, Status: "error", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	stalled.mu.Lock()
	stalled.run = &runState{status: "running", session: stalled}
	stalled.lastActivityAt = now.Add(-6 * time.Minute)
	stalled.mu.Unlock()
	running.mu.Lock()
	running.run = &runState{status: "running", session: running}
	running.lastActivityAt = now
	running.mu.Unlock()

	list, err := svc.ListTasks(ctx, TaskFilter{})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(list.Tasks) != 4 {
		t.Fatalf("default tasks = %+v", list.Tasks)
	}
	wantOrder := []string{
		taskIDFor(approval.row.ID),
		taskIDFor(failed.row.ID),
		taskIDFor(stalled.row.ID),
		taskIDFor(running.row.ID),
	}
	for i, want := range wantOrder {
		if list.Tasks[i].TaskID != want {
			t.Fatalf("order[%d] = %s, want %s (all=%+v)", i, list.Tasks[i].TaskID, want, list.Tasks)
		}
	}
	if !list.Tasks[0].WaitingApproval {
		t.Fatalf("approval task not marked waiting: %+v", list.Tasks[0])
	}
	if !list.Tasks[2].Stalled {
		t.Fatalf("stalled task not marked: %+v", list.Tasks[2])
	}
	if list.Tasks[3].Stalled {
		t.Fatalf("running task marked stalled: %+v", list.Tasks[3])
	}

	all, err := svc.ListTasks(ctx, TaskFilter{State: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Tasks) != 5 {
		t.Fatalf("state=all tasks = %+v", all.Tasks)
	}
	query, err := svc.ListTasks(ctx, TaskFilter{Query: "QUEUE"})
	if err != nil {
		t.Fatal(err)
	}
	if len(query.Tasks) != 1 || query.Tasks[0].TaskID != taskIDFor(stalled.row.ID) {
		t.Fatalf("query tasks = %+v", query.Tasks)
	}
	limited, err := svc.ListTasks(ctx, TaskFilter{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(limited.Tasks) != 1 || !limited.HasMore {
		t.Fatalf("limited = %+v", limited)
	}
}

func TestListTasksArchivedFilter(t *testing.T) {
	svc, _, _, ctx := newTestService(t)
	sess := testTask(t, svc, ctx, "chat_archived")
	if err := svc.store.SetSessionTitle(ctx, sess.row.ID, "归档任务"); err != nil {
		t.Fatal(err)
	}
	if err := svc.store.ArchiveSession(ctx, sess.row.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	list, err := svc.ListTasks(ctx, TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Tasks) != 0 {
		t.Fatalf("archived task in default list: %+v", list.Tasks)
	}
	all, err := svc.ListTasks(ctx, TaskFilter{IncludeArchived: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Tasks) != 1 {
		t.Fatalf("archived task missing with include_archived: %+v", all.Tasks)
	}
}

func TestTaskDetailToolActivityWithoutAssistantBody(t *testing.T) {
	svc, _, _, ctx := newTestService(t)
	sess := testTask(t, svc, ctx, "chat_detail")
	sess.mu.Lock()
	sess.run = &runState{
		status:  "running",
		session: sess,
		text:    "assistant secret prose",
		tools: []*toolLine{
			{Tool: "t1", Input: "one", Status: "done"},
			{Tool: "t2", Input: "line1\nline2", Status: "done"},
			{Tool: "t3", Input: strings.Repeat("i", 200), Status: "done"},
			{Tool: "t4", Input: "four", Status: "done", Output: strings.Repeat("x", 400)},
		},
	}
	sess.lastActivityAt = time.Now()
	sess.mu.Unlock()

	detail, err := svc.GetTaskDetail(ctx, taskIDFor(sess.row.ID))
	if err != nil {
		t.Fatalf("GetTaskDetail: %v", err)
	}
	if len(detail.RecentTools) != 3 {
		t.Fatalf("recent tools = %d", len(detail.RecentTools))
	}
	if detail.RecentTools[0].Tool != "t2" || detail.RecentTools[0].Input != "line1 line2" {
		t.Fatalf("first recent tool = %+v", detail.RecentTools[0])
	}
	if len([]rune(detail.RecentTools[1].Input)) > 121 {
		t.Fatalf("long input not truncated: %q", detail.RecentTools[1].Input)
	}
	if detail.OutputTail != strings.Repeat("x", 300) {
		t.Fatalf("output tail len=%d", len(detail.OutputTail))
	}
	raw, _ := json.Marshal(detail)
	if strings.Contains(string(raw), "assistant secret prose") {
		t.Fatalf("assistant body leaked: %s", raw)
	}

	idle := testTask(t, svc, ctx, "chat_idle")
	empty, err := svc.GetTaskDetail(ctx, taskIDFor(idle.row.ID))
	if err != nil {
		t.Fatal(err)
	}
	if empty.Reason != "no active run" || len(empty.RecentTools) != 0 {
		t.Fatalf("idle detail = %+v", empty)
	}
}

func TestTaskListBudget(t *testing.T) {
	svc, _, _, ctx := newTestService(t)
	for i := 0; i < 20; i++ {
		sess := testTask(t, svc, ctx, "chat_budget_"+string(rune('a'+i)))
		if err := svc.store.SetSessionTitle(ctx, sess.row.ID, strings.Repeat("测", 60)); err != nil {
			t.Fatal(err)
		}
	}
	list, err := svc.ListTasks(ctx, TaskFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > maxTaskListBytes {
		t.Fatalf("list JSON = %d bytes, want <= %d", len(raw), maxTaskListBytes)
	}
	for _, task := range list.Tasks {
		if task.TaskID == "" {
			t.Fatalf("task_id dropped: %+v", task)
		}
	}
	if !list.HasMore {
		t.Fatalf("budget trimming did not set has_more")
	}
}

func TestTaskIDStableAcrossClear(t *testing.T) {
	svc, _, _, ctx := newTestService(t)
	sess := testTask(t, svc, ctx, "chat_clear")
	if err := svc.store.SetSessionTitle(ctx, sess.row.ID, "标题保持"); err != nil {
		t.Fatal(err)
	}
	if err := svc.store.SetKernelSession(ctx, sess.row.ID, "ses_1"); err != nil {
		t.Fatal(err)
	}
	if err := svc.store.SetKernelSession(ctx, sess.row.ID, ""); err != nil {
		t.Fatal(err)
	}
	detail, err := svc.GetTaskDetail(ctx, taskIDFor(sess.row.ID))
	if err != nil {
		t.Fatal(err)
	}
	if detail.TaskID != taskIDFor(sess.row.ID) || detail.Title != "标题保持" || detail.KernelSessionID != "" {
		t.Fatalf("detail after clear = %+v", detail)
	}
}

func TestSamePromptTitleTouchesSession(t *testing.T) {
	svc, _, _, ctx, raw := newTaskTestServiceWithDB(t)
	sess := testTask(t, svc, ctx, "chat_same_title")
	if _, err := raw.Exec(`UPDATE sessions SET updated_at = ? WHERE id = ?`, time.Now().Add(-48*time.Hour).Unix(), sess.row.ID); err != nil {
		t.Fatal(err)
	}
	svc.notePromptAccepted(ctx, sess, "same prompt")
	svc.notePromptAccepted(ctx, sess, "same prompt")
	var updated int64
	if err := raw.QueryRow(`SELECT updated_at FROM sessions WHERE id = ?`, sess.row.ID).Scan(&updated); err != nil {
		t.Fatal(err)
	}
	if time.Unix(updated, 0).Before(time.Now().Add(-time.Minute)) {
		t.Fatalf("updated_at not refreshed: %v", time.Unix(updated, 0))
	}
}
