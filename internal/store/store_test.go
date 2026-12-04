package store

import (
	"context"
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
	n, kernels, err := st.ResetRunningRuns(ctx)
	if err != nil || n != 1 {
		t.Fatalf("reset running runs: n=%d err=%v", n, err)
	}
	if len(kernels) != 1 || kernels[0] != "ses_stale" {
		t.Fatalf("stale kernels = %v", kernels)
	}
	if err := st.FinishRun(ctx, run.ID, "done"); err != nil {
		t.Fatalf("finish run: %v", err)
	}
	if n, kernels, err := st.ResetRunningRuns(ctx); err != nil || n != 0 || len(kernels) != 0 {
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
