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

func TestResetRunningRunsExpiresPendingApprovals(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	sess, err := st.GetOrCreateSession(ctx, "feishu", "ou_1", "chat_1", "", "/work")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, Run{ID: "run-1", SessionID: sess.ID, Status: "running", StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for _, approval := range []Approval{
		{ID: "pending-ap", RunID: "run-1", PermissionID: "p1", Tool: "bash", Status: "pending", CreatedAt: time.Now()},
		{ID: "approved-ap", RunID: "run-1", PermissionID: "p2", Tool: "bash", Status: "approved", CreatedAt: time.Now()},
	} {
		if err := st.CreateApproval(ctx, approval); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := st.ResetRunningRuns(ctx, "claudecode"); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetApproval(ctx, "pending-ap")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "expired" || got.ResolvedAt == nil {
		t.Fatalf("pending approval survived restart: %+v", got)
	}
	got, err = st.GetApproval(ctx, "approved-ap")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "approved" {
		t.Fatalf("resolved approval changed: %+v", got)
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

func TestPruneRemovesOldRowsAndCheckpointsWAL(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	sess, err := st.GetOrCreateSession(ctx, "feishu", "ou_1", "chat_1", "", "/work")
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().AddDate(0, 0, -40)
	recent := time.Now()
	for _, run := range []Run{
		{ID: "old-run", SessionID: sess.ID, Status: "done", StartedAt: old},
		{ID: "new-run", SessionID: sess.ID, Status: "done", StartedAt: recent},
	} {
		if err := st.CreateRun(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	for _, approval := range []Approval{
		{ID: "old-ap", RunID: "old-run", PermissionID: "p1", Tool: "bash", Status: "approved", CreatedAt: old},
		{ID: "new-ap", RunID: "new-run", PermissionID: "p2", Tool: "bash", Status: "approved", CreatedAt: recent},
	} {
		if err := st.CreateApproval(ctx, approval); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO processed_events (platform, event_id, created_at) VALUES (?, ?, ?), (?, ?, ?)`,
		"feishu", "old-event", old.Unix(), "feishu", "new-event", recent.Unix()); err != nil {
		t.Fatal(err)
	}

	if err := st.Prune(ctx, time.Now().AddDate(0, 0, -30)); err != nil {
		t.Fatalf("prune: %v", err)
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := st.db.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := count(`SELECT COUNT(*) FROM runs WHERE id = 'old-run'`); got != 0 {
		t.Fatalf("old run survived prune")
	}
	if got := count(`SELECT COUNT(*) FROM runs WHERE id = 'new-run'`); got != 1 {
		t.Fatalf("recent run was pruned")
	}
	if got := count(`SELECT COUNT(*) FROM approvals WHERE id = 'old-ap'`); got != 0 {
		t.Fatalf("old approval survived prune")
	}
	if got := count(`SELECT COUNT(*) FROM approvals WHERE id = 'new-ap'`); got != 1 {
		t.Fatalf("recent approval was pruned")
	}
	if got := count(`SELECT COUNT(*) FROM processed_events WHERE event_id = 'old-event'`); got != 0 {
		t.Fatalf("old processed event survived prune")
	}
	if got := count(`SELECT COUNT(*) FROM processed_events WHERE event_id = 'new-event'`); got != 1 {
		t.Fatalf("recent processed event was pruned")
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
