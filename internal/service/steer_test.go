package service

import (
	"context"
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
