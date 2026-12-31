package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/store"
)

func testStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestLoadFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "schedules.json")
	data := `{
		"tasks": [
			{
				"id": "daily-brief",
				"name": "每日热点",
				"cron": "0 6 * * *",
				"tz": "Asia/Shanghai",
				"action": {"type": "shell", "command": "echo hi"}
			}
		]
	}`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	tasks, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].ID != "daily-brief" || tasks[0].Action.Command != "echo hi" {
		t.Fatalf("unexpected tasks: %+v", tasks)
	}

	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{"tasks":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFile(bad); err == nil {
		t.Fatal("LoadFile accepted empty task list")
	}
}

func TestNewValidatesTasks(t *testing.T) {
	st := testStore(t)
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	prompt := func(context.Context, Action) error { return nil }

	cases := []struct {
		name  string
		tasks []Task
	}{
		{"missing id", []Task{{Cron: "0 6 * * *", Action: Action{Type: "shell", Command: "true"}}}},
		{"duplicate id", []Task{
			{ID: "a", Cron: "0 6 * * *", Action: Action{Type: "shell", Command: "true"}},
			{ID: "a", Cron: "0 7 * * *", Action: Action{Type: "shell", Command: "true"}},
		}},
		{"bad cron", []Task{{ID: "a", Cron: "0 6 * *", Action: Action{Type: "shell", Command: "true"}}}},
		{"bad tz", []Task{{ID: "a", Cron: "0 6 * * *", TZ: "Mars/Olympus", Action: Action{Type: "shell", Command: "true"}}}},
		{"unknown action", []Task{{ID: "a", Cron: "0 6 * * *", Action: Action{Type: "http"}}}},
		{"shell without command", []Task{{ID: "a", Cron: "0 6 * * *", Action: Action{Type: "shell"}}}},
		{"prompt without target", []Task{{ID: "a", Cron: "0 6 * * *", Action: Action{Type: "prompt", Prompt: "hi"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(tc.tasks, st, t.TempDir(), log, prompt); err == nil {
				t.Fatal("New succeeded, want error")
			}
		})
	}
}

func TestInitialNext(t *testing.T) {
	st := testStore(t)
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	task := Task{
		ID: "daily", Cron: "0 6 * * *", TZ: "Asia/Shanghai",
		Action: Action{Type: "shell", Command: "true"},
	}
	s, err := New([]Task{task}, st, t.TempDir(), log, nil)
	if err != nil {
		t.Fatal(err)
	}
	rt := s.tasks[0]
	loc := rt.spec.loc

	// Never ran: wait for the next occurrence, do not run immediately.
	now := time.Date(2026, 12, 29, 5, 0, 0, 0, loc)
	got := s.initialNext(context.Background(), rt, now)
	want := time.Date(2026, 12, 29, 6, 0, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("never ran: got %v, want %v", got, want)
	}

	// Ran yesterday: next is today 06:00.
	last := time.Date(2026, 12, 28, 6, 0, 5, 0, loc)
	if err := st.SaveScheduledTaskState(context.Background(), store.ScheduledTaskState{
		TaskID: "daily", LastRunAt: last, LastStatus: "ok",
	}); err != nil {
		t.Fatal(err)
	}
	if got := s.initialNext(context.Background(), rt, now); !got.Equal(want) {
		t.Fatalf("yesterday: got %v, want %v", got, want)
	}

	// Restart shortly after the due time catches up once.
	now = time.Date(2026, 12, 29, 6, 10, 0, 0, loc)
	if got := s.initialNext(context.Background(), rt, now); !got.Equal(now) {
		t.Fatalf("catch-up: got %v, want %v", got, now)
	}

	// Restart hours later skips the stale run and waits for tomorrow.
	now = time.Date(2026, 12, 29, 12, 0, 0, 0, loc)
	want = time.Date(2026, 12, 30, 6, 0, 0, 0, loc)
	if got := s.initialNext(context.Background(), rt, now); !got.Equal(want) {
		t.Fatalf("stale missed: got %v, want %v", got, want)
	}
}

func TestExecuteShellTask(t *testing.T) {
	st := testStore(t)
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	dir := t.TempDir()
	task := Task{
		ID: "write", Cron: "0 6 * * *", TZ: "Asia/Shanghai",
		Action: Action{Type: "shell", Command: "printf hi > ran.txt"},
	}
	s, err := New([]Task{task}, st, dir, log, nil)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 29, 6, 0, 0, 0, time.UTC)
	s.wg.Add(1)
	s.execute(context.Background(), s.tasks[0], start)
	s.wg.Wait()

	raw, err := os.ReadFile(filepath.Join(dir, "ran.txt"))
	if err != nil {
		t.Fatalf("task did not create file: %v", err)
	}
	if string(raw) != "hi" {
		t.Fatalf("file content = %q, want hi", raw)
	}
	state, found, err := st.GetScheduledTaskState(context.Background(), "write")
	if err != nil {
		t.Fatal(err)
	}
	if !found || state.LastStatus != "ok" || !state.LastRunAt.Equal(start) {
		t.Fatalf("state = %+v (found=%v), want ok at %v", state, found, start)
	}
}

func TestExecuteShellFailureAndPromptTask(t *testing.T) {
	st := testStore(t)
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	var got Action
	prompt := func(_ context.Context, action Action) error {
		got = action
		return nil
	}
	tasks := []Task{
		{
			ID: "fail", Cron: "0 6 * * *",
			Action: Action{Type: "shell", Command: "exit 3"},
		},
		{
			ID: "prompt", Cron: "0 7 * * *",
			Action: Action{
				Type: "prompt", Prompt: "say hi",
				Platform: "feishu", UserID: "u1", ChatID: "c1",
			},
		},
	}
	s, err := New(tasks, st, t.TempDir(), log, prompt)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 29, 6, 0, 0, 0, time.UTC)
	for _, rt := range s.tasks {
		s.wg.Add(1)
		s.execute(context.Background(), rt, start)
	}
	s.wg.Wait()

	state, _, err := st.GetScheduledTaskState(context.Background(), "fail")
	if err != nil {
		t.Fatal(err)
	}
	if state.LastStatus != "failed" {
		t.Fatalf("fail state = %+v, want failed", state)
	}
	state, _, err = st.GetScheduledTaskState(context.Background(), "prompt")
	if err != nil {
		t.Fatal(err)
	}
	if state.LastStatus != "ok" {
		t.Fatalf("prompt state = %+v, want ok", state)
	}
	if got.Prompt != "say hi" || got.ChatID != "c1" {
		t.Fatalf("prompt action = %+v", got)
	}
}

func TestExecutePromptBusyRetriesThenSkips(t *testing.T) {
	st := testStore(t)
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	calls := 0
	prompt := func(context.Context, Action) error {
		calls++
		return ErrSessionBusy
	}
	task := Task{
		ID: "busy", Cron: "0 7 * * *",
		Action: Action{
			Type: "prompt", Prompt: "hi",
			Platform: "feishu", UserID: "u1", ChatID: "c1",
		},
	}
	s, err := New([]Task{task}, st, t.TempDir(), log, prompt)
	if err != nil {
		t.Fatal(err)
	}
	s.busyRetryFor = 50 * time.Millisecond
	s.busyRetryEvery = 10 * time.Millisecond
	s.wg.Add(1)
	s.execute(context.Background(), s.tasks[0], time.Now())
	s.wg.Wait()
	state, _, err := st.GetScheduledTaskState(context.Background(), "busy")
	if err != nil {
		t.Fatal(err)
	}
	if state.LastStatus != "skipped" {
		t.Fatalf("state = %+v, want skipped", state)
	}
	if calls < 2 {
		t.Fatalf("busy prompt was not retried: calls=%d", calls)
	}
}

func TestExecutePromptBusyRetriesThenSucceeds(t *testing.T) {
	st := testStore(t)
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	calls := 0
	prompt := func(context.Context, Action) error {
		calls++
		if calls < 3 {
			return ErrSessionBusy
		}
		return nil
	}
	task := Task{
		ID: "eventually", Cron: "0 7 * * *",
		Action: Action{
			Type: "prompt", Prompt: "hi",
			Platform: "feishu", UserID: "u1", ChatID: "c1",
		},
	}
	s, err := New([]Task{task}, st, t.TempDir(), log, prompt)
	if err != nil {
		t.Fatal(err)
	}
	s.busyRetryFor = time.Second
	s.busyRetryEvery = time.Millisecond
	s.wg.Add(1)
	s.execute(context.Background(), s.tasks[0], time.Now())
	s.wg.Wait()
	state, _, err := st.GetScheduledTaskState(context.Background(), "eventually")
	if err != nil {
		t.Fatal(err)
	}
	if state.LastStatus != "ok" || calls != 3 {
		t.Fatalf("state = %+v calls=%d, want ok after 3 calls", state, calls)
	}
}

func TestExecutePromptFailureIsRecorded(t *testing.T) {
	st := testStore(t)
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	prompt := func(context.Context, Action) error { return errors.New("boom") }
	task := Task{
		ID: "p", Cron: "0 7 * * *",
		Action: Action{
			Type: "prompt", Prompt: "hi",
			Platform: "feishu", UserID: "u1", ChatID: "c1",
		},
	}
	s, err := New([]Task{task}, st, t.TempDir(), log, prompt)
	if err != nil {
		t.Fatal(err)
	}
	s.wg.Add(1)
	s.execute(context.Background(), s.tasks[0], time.Now())
	s.wg.Wait()
	state, _, err := st.GetScheduledTaskState(context.Background(), "p")
	if err != nil {
		t.Fatal(err)
	}
	if state.LastStatus != "failed" {
		t.Fatalf("state = %+v, want failed", state)
	}
}
