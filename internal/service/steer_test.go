package service

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

func (f *fakeAgent) Steer(ctx context.Context, session agent.Session, text string) error {
	f.mu.Lock()
	fn := f.steerFn
	err := f.steerErr
	f.steers = append(f.steers, session.ID+": "+text)
	f.steerTaskIDs = append(f.steerTaskIDs, session.TaskID)
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, session, text)
	}
	return err
}

// steerlessAgent hides fakeAgent.Steer so tests can exercise the Agent port's
// optional Steerer capability.
type steerlessAgent struct {
	agent.Agent
}

func fakeSteers(fa *fakeAgent) []string {
	fa.mu.Lock()
	defer fa.mu.Unlock()
	return append([]string(nil), fa.steers...)
}

func fakeUpdatedCount(fc *fakeChannel, match func(domain.Outbound) bool) int {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	n := 0
	for _, msg := range fc.updated {
		if match(msg) {
			n++
		}
	}
	return n
}

func waitEvent(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func waitErr(t *testing.T, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for command to finish")
		return nil
	}
}

func TestSteerInjectsIntoActiveRun(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("/steer 别改测试")); err != nil {
		t.Fatal(err)
	}
	if got := fc.lastSent().Text; !strings.Contains(got, "已插入当前任务") {
		t.Fatalf("steer ack = %q", got)
	}
	steers := fakeSteers(fa)
	if len(steers) != 1 || !strings.Contains(steers[0], "别改测试") {
		t.Fatalf("steers = %v", steers)
	}
	if prompts := fakePrompts(fa); len(prompts) != 1 {
		t.Fatalf("steer started a new prompt: %v", prompts)
	}

	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventSteerDelivered, SessionID: "ses_1"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventTextDelta, SessionID: "ses_1", Delta: "好"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})

	final := fc.lastUpdatedMsg()
	if !final.Final || !strings.Contains(final.Text, "好") || !strings.Contains(final.Title, "完成") {
		t.Fatalf("final card = %+v", final)
	}
	progressCards := 0
	for _, text := range fakeSentTexts(fc) {
		if strings.Contains(text, "正在处理") {
			progressCards++
		}
	}
	if progressCards != 1 {
		t.Fatalf("progress cards = %d, want 1; sent=%v", progressCards, fakeSentTexts(fc))
	}
	sess := sessionByKey(svc)
	sess.mu.Lock()
	active := sess.run
	sess.mu.Unlock()
	if active != nil {
		t.Fatal("run did not finish after idle")
	}
}

func TestSteerUnsupportedFallsBackToFrontOfQueue(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	svc.agent = steerlessAgent{Agent: fa}
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("B")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("/steer C")); err != nil {
		t.Fatal(err)
	}
	if got := fc.lastSent().Text; !strings.Contains(got, "队首") {
		t.Fatalf("fallback notice = %q", got)
	}
	snap := queueSnapshot(sessionByKey(svc))
	if len(snap) != 2 || !strings.Contains(snap[0].promptText, "C") || !strings.Contains(snap[1].promptText, "B") {
		t.Fatalf("queue order = %+v", snap)
	}

	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventTextDelta, SessionID: "ses_1", Delta: "done"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})
	waitFor(t, 2*time.Second, func() bool {
		prompts := fakePrompts(fa)
		return len(prompts) >= 2 && strings.Contains(prompts[1], "C")
	})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventTextDelta, SessionID: "ses_1", Delta: "done"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})
	waitFor(t, 2*time.Second, func() bool {
		prompts := fakePrompts(fa)
		return len(prompts) >= 3 && strings.Contains(prompts[2], "B")
	})
	if prompts := fakePrompts(fa); len(prompts) != 3 {
		t.Fatalf("prompts = %v", prompts)
	}
}

func TestSteerNoActiveTurnStartsNormalPrompt(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("/steer hello")); err != nil {
		t.Fatal(err)
	}
	prompts := fakePrompts(fa)
	if len(prompts) != 1 || !strings.Contains(prompts[0], "hello") {
		t.Fatalf("prompts = %v", prompts)
	}
	if steers := fakeSteers(fa); len(steers) != 0 {
		t.Fatalf("steers = %v", steers)
	}
	if !hasTextContaining(fakeSentTexts(fc), "正在处理") {
		t.Fatalf("progress card missing: %v", fakeSentTexts(fc))
	}
}

func TestSteerRaceWithIdleDefersFinish(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	fa.mu.Lock()
	fa.steerFn = func(context.Context, agent.Session, string) error {
		close(entered)
		<-release
		return nil
	}
	fa.mu.Unlock()

	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("queued")); err != nil {
		t.Fatal(err)
	}
	steerDone := make(chan error, 1)
	go func() { steerDone <- svc.Handle(ctx, inbound("/steer x")) }()
	waitEvent(t, entered, "steer call to block")

	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventTextDelta, SessionID: "ses_1", Delta: "work"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})

	sess := sessionByKey(svc)
	sess.mu.Lock()
	run := sess.run
	final := run != nil && run.final
	deferred := run != nil && run.deferredTerminal != nil
	inFlight := 0
	if run != nil {
		inFlight = run.steerInFlight
	}
	sess.mu.Unlock()
	if run == nil || final {
		t.Fatalf("run finalized while steer was in flight: run=%+v final=%v", run, final)
	}
	if !deferred || inFlight != 1 {
		t.Fatalf("steer state deferred=%v inFlight=%d, want true/1", deferred, inFlight)
	}
	time.Sleep(20 * time.Millisecond)
	if prompts := fakePrompts(fa); len(prompts) != 1 {
		t.Fatalf("queued prompt started while terminal was deferred: %v", prompts)
	}

	unblock()
	if err := waitErr(t, steerDone); err != nil {
		t.Fatalf("steer command: %v", err)
	}
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventSteerDelivered, SessionID: "ses_1"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventTextDelta, SessionID: "ses_1", Delta: "continued"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})

	waitFor(t, 2*time.Second, func() bool {
		prompts := fakePrompts(fa)
		return len(prompts) >= 2 && strings.Contains(prompts[1], "queued")
	})
	finals := fakeUpdatedCount(fc, func(msg domain.Outbound) bool {
		return msg.Final && strings.Contains(msg.Text, "continued")
	})
	if finals != 1 {
		t.Fatalf("final updates for steered run = %d, want 1; updated=%v", finals, fakeUpdatedTexts(fc))
	}
}

func TestSteerDeferredTerminalFinishesAfterGrace(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	svc.steerGrace = 20 * time.Millisecond
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("/steer x")); err != nil {
		t.Fatal(err)
	}
	if steers := fakeSteers(fa); len(steers) != 1 {
		t.Fatalf("steers = %v", steers)
	}
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventTextDelta, SessionID: "ses_1", Delta: "work"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})

	sess := sessionByKey(svc)
	waitFor(t, 2*time.Second, func() bool {
		sess.mu.Lock()
		defer sess.mu.Unlock()
		return sess.run == nil
	})
	final := fc.lastUpdatedMsg()
	if !final.Final || !strings.Contains(final.Text, "work") {
		t.Fatalf("final card after grace = %+v", final)
	}
}

func TestSteerWhileCompactingRejected(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("/stop")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("/compact")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("/steer x")); err != nil {
		t.Fatal(err)
	}
	if got := fc.lastSent().Text; !strings.Contains(got, "正在压缩") {
		t.Fatalf("steer while compacting = %q", got)
	}
	if steers := fakeSteers(fa); len(steers) != 0 {
		t.Fatalf("steer reached agent during compaction: %v", steers)
	}
	if prompts := fakePrompts(fa); len(prompts) != 1 {
		t.Fatalf("prompts = %v", prompts)
	}
}

func TestStopOverridesInFlightSteer(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	fa.mu.Lock()
	fa.steerFn = func(context.Context, agent.Session, string) error {
		close(entered)
		<-release
		return nil
	}
	fa.mu.Unlock()

	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("queued")); err != nil {
		t.Fatal(err)
	}
	steerDone := make(chan error, 1)
	go func() { steerDone <- svc.Handle(ctx, inbound("/steer x")) }()
	waitEvent(t, entered, "steer call to block")

	if err := svc.Handle(ctx, inbound("/stop")); err != nil {
		t.Fatal(err)
	}
	if got := fc.lastSent().Text; !strings.Contains(got, "已停止") || !strings.Contains(got, "清空 1 条") {
		t.Fatalf("stop reply = %q", got)
	}
	unblock()
	if err := waitErr(t, steerDone); err != nil {
		t.Fatalf("steer command: %v", err)
	}
	if !hasTextContaining(fakeSentTexts(fc), "未插入") {
		t.Fatalf("late steer notice missing: %v", fakeSentTexts(fc))
	}
	sess := sessionByKey(svc)
	sess.mu.Lock()
	active := sess.run
	queued := sess.queue.len()
	sess.mu.Unlock()
	if active != nil {
		t.Fatal("run still active after stop")
	}
	if queued != 0 {
		t.Fatalf("queue len = %d, want 0", queued)
	}
	if prompts := fakePrompts(fa); len(prompts) != 1 {
		t.Fatalf("queued prompt started after stop: %v", prompts)
	}
	if steers := fakeSteers(fa); len(steers) != 1 {
		t.Fatalf("steers = %v", steers)
	}
}

func TestSteerDeliveredBeforeReturnDoesNotDefer(t *testing.T) {
	svc, fa, _, ctx := newTestService(t)
	svc.steerGrace = 300 * time.Millisecond
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	fa.mu.Lock()
	fa.steerFn = func(context.Context, agent.Session, string) error {
		close(entered)
		<-release
		return nil
	}
	fa.mu.Unlock()

	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	steerDone := make(chan error, 1)
	go func() { steerDone <- svc.Handle(ctx, inbound("/steer x")) }()
	waitEvent(t, entered, "steer call to block")

	// The kernel acknowledges delivery before the backend call returns.
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventSteerDelivered, SessionID: "ses_1"})
	unblock()
	if err := waitErr(t, steerDone); err != nil {
		t.Fatalf("steer command: %v", err)
	}
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventTextDelta, SessionID: "ses_1", Delta: "done"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})

	sess := sessionByKey(svc)
	waitFor(t, 100*time.Millisecond, func() bool {
		sess.mu.Lock()
		defer sess.mu.Unlock()
		return sess.run == nil
	})
}

func TestStopOverridesDeferredSteerDuringAbort(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	steerEntered := make(chan struct{})
	steerRelease := make(chan struct{})
	var steerOnce sync.Once
	unblockSteer := func() { steerOnce.Do(func() { close(steerRelease) }) }
	t.Cleanup(unblockSteer)
	fa.mu.Lock()
	fa.steerFn = func(context.Context, agent.Session, string) error {
		close(steerEntered)
		<-steerRelease
		return errors.New("steer failed")
	}
	fa.mu.Unlock()

	abortEntered := make(chan struct{})
	abortRelease := make(chan struct{})
	var abortOnce sync.Once
	unblockAbort := func() { abortOnce.Do(func() { close(abortRelease) }) }
	t.Cleanup(unblockAbort)
	fa.mu.Lock()
	fa.abortFn = func(context.Context, string) error {
		close(abortEntered)
		<-abortRelease
		return nil
	}
	fa.mu.Unlock()

	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	steerDone := make(chan error, 1)
	go func() { steerDone <- svc.Handle(ctx, inbound("/steer x")) }()
	waitEvent(t, steerEntered, "steer call to block")

	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventTextDelta, SessionID: "ses_1", Delta: "work"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})

	stopDone := make(chan error, 1)
	go func() { stopDone <- svc.Handle(ctx, inbound("/stop")) }()
	waitEvent(t, abortEntered, "abort call to block")

	unblockSteer()
	if err := waitErr(t, steerDone); err != nil {
		t.Fatalf("steer command: %v", err)
	}
	sess := sessionByKey(svc)
	sess.mu.Lock()
	run := sess.run
	final := run != nil && run.final
	status := ""
	if run != nil {
		status = run.status
	}
	sess.mu.Unlock()
	if run == nil || final {
		t.Fatalf("run finalized during abort: run=%+v final=%v status=%q", run, final, status)
	}
	if !hasTextContaining(fakeSentTexts(fc), "未插入") {
		t.Fatalf("steer notice missing: %v", fakeSentTexts(fc))
	}

	unblockAbort()
	if err := waitErr(t, stopDone); err != nil {
		t.Fatalf("stop command: %v", err)
	}
	if got := fc.lastUpdated(); !strings.Contains(got, "停止") {
		t.Fatalf("final card = %q", got)
	}
}

func TestCwdAndSchedulerBlockedWhilePreparingPrompt(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	sess, err := svc.sessionFor(ctx, inbound("/status"))
	if err != nil {
		t.Fatal(err)
	}
	sess.mu.Lock()
	oldWorkdir := sess.row.Workdir
	sess.mu.Unlock()

	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	in := inbound("upload")
	in.Files = []domain.InboundFile{{
		Name: "note.txt",
		MIME: "text/plain",
		Size: 4,
		Open: func(context.Context) (io.ReadCloser, error) {
			close(entered)
			<-release
			return io.NopCloser(strings.NewReader("data")), nil
		},
	}}
	handleDone := make(chan error, 1)
	go func() { handleDone <- svc.Handle(ctx, in) }()
	waitEvent(t, entered, "file download to block")

	newDir := t.TempDir()
	if err := svc.Handle(ctx, inbound("/cwd "+newDir)); err != nil {
		t.Fatal(err)
	}
	if got := fc.lastSent().Text; !strings.Contains(got, "还在执行") {
		t.Fatalf("/cwd during prompt preparation = %q", got)
	}
	if err := svc.RunScheduledPrompt(ctx, "feishu", "ou_1", "chat_1", "", "scheduled"); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("scheduled prompt during preparation = %v, want ErrSessionBusy", err)
	}

	unblock()
	if err := waitErr(t, handleDone); err != nil {
		t.Fatalf("prompt handle: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool { return len(fakePrompts(fa)) == 1 })
	prompts := fakePrompts(fa)
	if !strings.Contains(prompts[0], oldWorkdir) {
		t.Fatalf("prompt used wrong workdir: %q (want %q)", prompts[0], oldWorkdir)
	}
	sess.mu.Lock()
	workdir := sess.row.Workdir
	sess.mu.Unlock()
	if workdir != oldWorkdir {
		t.Fatalf("workdir changed during preparation: %q -> %q", oldWorkdir, workdir)
	}
}
