package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "workbench.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestSessionLifecycle(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	first, err := st.GetOrCreateSession(ctx, "feishu", "ou_1", "chat_1", "", "/tmp/work")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	second, err := st.GetOrCreateSession(ctx, "feishu", "ou_1", "chat_1", "", "/tmp/other")
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if first.ID != second.ID {
		t.Fatalf("session was not reused: %d != %d", first.ID, second.ID)
	}
	if second.Workdir != "/tmp/work" {
		t.Fatalf("workdir changed unexpectedly: %q", second.Workdir)
	}

	if err := st.SetKernelSession(ctx, first.ID, "ses_123"); err != nil {
		t.Fatalf("set kernel: %v", err)
	}
	byKernel, err := st.GetSessionByKernelID(ctx, "ses_123")
	if err != nil {
		t.Fatalf("get by kernel: %v", err)
	}
	if byKernel.ID != first.ID {
		t.Fatalf("wrong session for kernel id: %d", byKernel.ID)
	}

	rows, err := st.ListSessions(ctx, 10)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected one session, got %d", len(rows))
	}
}

func TestRunsAndApprovals(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	sess, err := st.GetOrCreateSession(ctx, "telegram", "42", "chat", "", "/work")
	if err != nil {
		t.Fatal(err)
	}
	run := Run{ID: "run-1", SessionID: sess.ID, Status: "running", StartedAt: time.Now()}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatalf("create run: %v", err)
	}
	if err := st.SetKernelSession(ctx, sess.ID, "ses_stale"); err != nil {
		t.Fatalf("set kernel session: %v", err)
	}
	n, kernels, err := st.ResetRunningRuns(ctx, "claudecode")
	if err != nil || n != 1 {
		t.Fatalf("reset running runs: n=%d err=%v", n, err)
	}
	if len(kernels) != 1 || kernels[0] != "ses_stale" {
		t.Fatalf("stale kernels = %v", kernels)
	}
	if err := st.FinishRun(ctx, run.ID, "done"); err != nil {
		t.Fatalf("finish run: %v", err)
	}
	if n, kernels, err := st.ResetRunningRuns(ctx, "claudecode"); err != nil || n != 0 || len(kernels) != 0 {
		t.Fatalf("finished run was reset: n=%d kernels=%v err=%v", n, kernels, err)
	}

	approval := Approval{
		ID: "ap-1", RunID: run.ID, PermissionID: "per-1", Tool: "bash",
		ArgsDigest: "pwd", Status: "pending", CreatedAt: time.Now(),
	}
	if err := st.CreateApproval(ctx, approval); err != nil {
		t.Fatalf("create approval: %v", err)
	}
	got, err := st.GetApproval(ctx, "ap-1")
	if err != nil {
		t.Fatalf("get approval: %v", err)
	}
	if got.Status != "pending" || got.Tool != "bash" {
		t.Fatalf("unexpected approval: %+v", got)
	}
	if err := st.ResolveApproval(ctx, "ap-1", "approved"); err != nil {
		t.Fatalf("resolve approval: %v", err)
	}
	got, err = st.GetApproval(ctx, "ap-1")
	if err != nil {
		t.Fatalf("get approval after resolve: %v", err)
	}
	if got.Status != "approved" || got.ResolvedAt == nil {
		t.Fatalf("approval was not resolved: %+v", got)
	}
}

func TestResetRunningRunsOnlyMatchesBackend(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	oc, err := st.GetOrCreateSession(ctx, "feishu", "ou_1", "chat_1", "", "/work")
	if err != nil {
		t.Fatal(err)
	}
	cc, err := st.GetOrCreateSession(ctx, "telegram", "42", "chat_2", "", "/work")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSessionBackend(ctx, oc.ID, "opencode"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSessionBackend(ctx, cc.ID, "claudecode"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetKernelSession(ctx, oc.ID, "oc_stale"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetKernelSession(ctx, cc.ID, "cc_stale"); err != nil {
		t.Fatal(err)
	}
	for _, run := range []Run{
		{ID: "run-oc", SessionID: oc.ID, Status: "running", StartedAt: time.Now()},
		{ID: "run-cc", SessionID: cc.ID, Status: "running", StartedAt: time.Now()},
	} {
		if err := st.CreateRun(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	n, kernels, err := st.ResetRunningRuns(ctx, "claudecode")
	if err != nil || n != 2 || len(kernels) != 1 || kernels[0] != "cc_stale" {
		t.Fatalf("reset claudecode: n=%d kernels=%v err=%v", n, kernels, err)
	}
}

func TestOpenMigratesBackendColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE sessions (
			id                INTEGER PRIMARY KEY AUTOINCREMENT,
			platform          TEXT    NOT NULL,
			user_id           TEXT    NOT NULL,
			chat_id           TEXT    NOT NULL,
			thread_id         TEXT    NOT NULL DEFAULT '',
			kernel_session_id TEXT    NOT NULL DEFAULT '',
			workdir           TEXT    NOT NULL DEFAULT '',
			created_at        INTEGER NOT NULL,
			updated_at        INTEGER NOT NULL,
			UNIQUE (platform, user_id, chat_id, thread_id)
		);
		INSERT INTO sessions (platform, user_id, chat_id, thread_id, kernel_session_id, workdir, created_at, updated_at)
		VALUES ('feishu', 'ou_1', 'chat_1', '', 'ses_old', '/work', 1, 1);
	`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(path)
	if err != nil {
		t.Fatalf("open old database: %v", err)
	}
	defer st.Close()
	row, err := st.GetOrCreateSession(context.Background(), "feishu", "ou_1", "chat_1", "", "/work")
	if err != nil {
		t.Fatal(err)
	}
	if row.Backend != "opencode" || row.KernelSessionID != "ses_old" {
		t.Fatalf("migrated row = %+v", row)
	}
}

func TestDedupe(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	fresh, err := st.MarkEventProcessed(ctx, "feishu", "evt-1")
	if err != nil || !fresh {
		t.Fatalf("first event: fresh=%v err=%v", fresh, err)
	}
	fresh, err = st.MarkEventProcessed(ctx, "feishu", "evt-1")
	if err != nil {
		t.Fatal(err)
	}
	if fresh {
		t.Fatal("duplicate event was accepted")
	}
}
