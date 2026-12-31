package service

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !cond() {
		t.Fatalf("condition not met within %s", timeout)
	}
}

func fakePrompts(fa *fakeAgent) []string {
	fa.mu.Lock()
	defer fa.mu.Unlock()
	return append([]string(nil), fa.prompts...)
}

func fakeSentTexts(fc *fakeChannel) []string {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	out := make([]string, 0, len(fc.sent))
	for _, msg := range fc.sent {
		out = append(out, msg.Text)
	}
	return out
}

func fakeUpdatedTexts(fc *fakeChannel) []string {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	out := make([]string, 0, len(fc.updated))
	for _, msg := range fc.updated {
		out = append(out, msg.Text)
	}
	return out
}

func hasTextContaining(texts []string, want string) bool {
	for _, text := range texts {
		if strings.Contains(text, want) {
			return true
		}
	}
	return false
}

func sessionByKey(svc *Service) *sessionState {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	for _, sess := range svc.sessions {
		return sess
	}
	return nil
}

func queueLen(sess *sessionState) int {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.queue.len()
}

func queueSnapshot(sess *sessionState) []promptJob {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.queue.snapshot()
}

func uploadPathFromPrompt(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "- note.txt: ") {
			continue
		}
		rest := strings.TrimPrefix(line, "- note.txt: ")
		if i := strings.Index(rest, " ("); i >= 0 {
			return rest[:i]
		}
	}
	return ""
}

func TestBusyPromptsQueueAndRunFIFO(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("second")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("third")); err != nil {
		t.Fatal(err)
	}
	if prompts := fakePrompts(fa); len(prompts) != 1 || !strings.Contains(prompts[0], "first") {
		t.Fatalf("prompts while busy = %v", prompts)
	}
	sent := fakeSentTexts(fc)
	if !hasTextContaining(sent, "第 1 条") || !hasTextContaining(sent, "第 2 条") {
		t.Fatalf("queue acknowledgements missing: %v", sent)
	}

	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventTextDelta, SessionID: "ses_1", Delta: "one"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})
	waitFor(t, 2*time.Second, func() bool {
		prompts := fakePrompts(fa)
		return len(prompts) >= 2 && strings.Contains(prompts[1], "second")
	})
	sess := sessionByKey(svc)
	sess.mu.Lock()
	active := sess.run
	sess.mu.Unlock()
	if active == nil {
		t.Fatal("second run is not active")
	}

	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventTextDelta, SessionID: "ses_1", Delta: "two"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})
	waitFor(t, 2*time.Second, func() bool {
		prompts := fakePrompts(fa)
		return len(prompts) >= 3 && strings.Contains(prompts[2], "third")
	})
	if prompts := fakePrompts(fa); len(prompts) != 3 {
		t.Fatalf("prompts = %v", prompts)
	}
}

func TestQueuePumpStartsOnlyOneRun(t *testing.T) {
	svc, fa, _, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("second")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("third")); err != nil {
		t.Fatal(err)
	}
	sess := sessionByKey(svc)
	sess.mu.Lock()
	sess.run = nil
	sess.mu.Unlock()

	var wg chan struct{} = make(chan struct{}, 8)
	for i := 0; i < 8; i++ {
		go func() {
			svc.pumpQueue(ctx, sess)
			wg <- struct{}{}
		}()
	}
	for i := 0; i < 8; i++ {
		<-wg
	}
	waitFor(t, 2*time.Second, func() bool { return len(fakePrompts(fa)) >= 2 })
	if prompts := fakePrompts(fa); len(prompts) != 2 {
		t.Fatalf("prompts = %v, want exactly one new run", prompts)
	}
	if got := queueLen(sess); got != 1 {
		t.Fatalf("queue len = %d, want 1", got)
	}
	sess.mu.Lock()
	active := sess.run
	sess.mu.Unlock()
	if active == nil {
		t.Fatal("pumped run is not active")
	}
}

func TestQueueFullRejectsNewPrompt(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxQueuedPrompts; i++ {
		if err := svc.Handle(ctx, inbound("queued")); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.Handle(ctx, inbound("overflow")); err != nil {
		t.Fatal(err)
	}
	sess := sessionByKey(svc)
	if got := queueLen(sess); got != maxQueuedPrompts {
		t.Fatalf("queue len = %d, want %d", got, maxQueuedPrompts)
	}
	if prompts := fakePrompts(fa); len(prompts) != 1 {
		t.Fatalf("prompts = %v", prompts)
	}
	if !hasTextContaining(fakeSentTexts(fc), "已达上限") {
		t.Fatalf("queue full notice missing: %v", fakeSentTexts(fc))
	}
}

func TestQueuedFilesSavedAtEnqueue(t *testing.T) {
	svc, fa, _, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	var opens atomic.Int32
	in := inbound("check my file")
	in.Files = []domain.InboundFile{{
		Name: "note.txt",
		MIME: "text/plain",
		Size: 4,
		Open: func(context.Context) (io.ReadCloser, error) {
			opens.Add(1)
			return io.NopCloser(strings.NewReader("data")), nil
		},
	}}
	if err := svc.Handle(ctx, in); err != nil {
		t.Fatal(err)
	}
	if got := opens.Load(); got != 1 {
		t.Fatalf("file Open calls at enqueue = %d, want 1", got)
	}
	sess := sessionByKey(svc)
	snap := queueSnapshot(sess)
	if len(snap) != 1 {
		t.Fatalf("queue = %+v", snap)
	}
	path := uploadPathFromPrompt(snap[0].promptText)
	if path == "" || !strings.Contains(path, uploadSubdir) {
		t.Fatalf("queued prompt missing upload path: %q", snap[0].promptText)
	}
	if len(snap[0].in.Files) != 0 {
		t.Fatalf("queued job retained inbound files: %+v", snap[0].in.Files)
	}

	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventTextDelta, SessionID: "ses_1", Delta: "done"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})
	waitFor(t, 2*time.Second, func() bool { return len(fakePrompts(fa)) >= 2 })
	prompts := fakePrompts(fa)
	if !strings.Contains(prompts[1], path) {
		t.Fatalf("started queued prompt lost upload path %q: %q", path, prompts[1])
	}
}

func TestRunErrorStillDrainsQueue(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("second")); err != nil {
		t.Fatal(err)
	}
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventRunError, SessionID: "ses_1", Error: "boom"})
	waitFor(t, 2*time.Second, func() bool {
		prompts := fakePrompts(fa)
		return len(prompts) >= 2 && strings.Contains(prompts[1], "second")
	})
	if !hasTextContaining(fakeUpdatedTexts(fc), "boom") {
		t.Fatalf("error card missing: %v", fakeUpdatedTexts(fc))
	}
}

func TestStopAbortFailurePreservesQueueAndRun(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("second")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("third")); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	fa.abortErr = errors.New("abort timeout")
	fa.mu.Unlock()

	if err := svc.Handle(ctx, inbound("/stop")); err != nil {
		t.Fatal(err)
	}
	if got := fc.lastSent().Text; !strings.Contains(got, "未能确认") {
		t.Fatalf("stop failure notice = %q", got)
	}
	sess := sessionByKey(svc)
	sess.mu.Lock()
	active := sess.run
	queued := sess.queue.len()
	sess.mu.Unlock()
	if active == nil {
		t.Fatal("run cleared although abort was not confirmed")
	}
	if queued != 2 {
		t.Fatalf("queue len = %d, want 2", queued)
	}
	if prompts := fakePrompts(fa); len(prompts) != 1 {
		t.Fatalf("queued prompt started after failed stop: %v", prompts)
	}
}

func TestStopClearsQueueAfterConfirmedAbort(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("second")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("third")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("/stop")); err != nil {
		t.Fatal(err)
	}
	got := fc.lastSent().Text
	if !strings.Contains(got, "已停止") || !strings.Contains(got, "清空 2 条") {
		t.Fatalf("stop reply = %q", got)
	}
	sess := sessionByKey(svc)
	sess.mu.Lock()
	active := sess.run
	queued := sess.queue.len()
	sess.mu.Unlock()
	if active != nil {
		t.Fatal("run still active after confirmed stop")
	}
	if queued != 0 {
		t.Fatalf("queue len = %d, want 0", queued)
	}
	if prompts := fakePrompts(fa); len(prompts) != 1 {
		t.Fatalf("queued prompt started after stop: %v", prompts)
	}
}

func TestStopWithoutRunClearsQueue(t *testing.T) {
	svc, _, fc, ctx := newTestService(t)
	sess, err := svc.sessionFor(ctx, inbound("/status"))
	if err != nil {
		t.Fatal(err)
	}
	sess.mu.Lock()
	sess.queue.push(promptJob{in: inbound("q1"), promptText: "q1", titleText: "q1"})
	sess.queue.push(promptJob{in: inbound("q2"), promptText: "q2", titleText: "q2"})
	sess.mu.Unlock()

	if err := svc.Handle(ctx, inbound("/stop")); err != nil {
		t.Fatal(err)
	}
	if got := fc.lastSent().Text; !strings.Contains(got, "清空 2 条") {
		t.Fatalf("stop reply = %q", got)
	}
	if got := queueLen(sess); got != 0 {
		t.Fatalf("queue len = %d, want 0", got)
	}
}

func TestQueueCommandListsAndClears(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("alpha")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("beta")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("/status")); err != nil {
		t.Fatal(err)
	}
	if got := fc.lastSent().Text; !strings.Contains(got, "队列: 2") {
		t.Fatalf("status reply = %q", got)
	}
	if err := svc.Handle(ctx, inbound("/queue")); err != nil {
		t.Fatal(err)
	}
	if got := fc.lastSent().Text; !strings.Contains(got, "alpha") || !strings.Contains(got, "beta") {
		t.Fatalf("queue listing = %q", got)
	}
	if err := svc.Handle(ctx, inbound("/queue clear")); err != nil {
		t.Fatal(err)
	}
	if got := fc.lastSent().Text; !strings.Contains(got, "清空 2 条") {
		t.Fatalf("queue clear reply = %q", got)
	}
	sess := sessionByKey(svc)
	sess.mu.Lock()
	active := sess.run
	queued := sess.queue.len()
	sess.mu.Unlock()
	if active == nil {
		t.Fatal("queue clear stopped the active run")
	}
	if queued != 0 {
		t.Fatalf("queue len = %d, want 0", queued)
	}
	if prompts := fakePrompts(fa); len(prompts) != 1 {
		t.Fatalf("prompts = %v", prompts)
	}
}

func TestCommandsRejectedWhileQueueNonEmpty(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("queued")); err != nil {
		t.Fatal(err)
	}
	sess := sessionByKey(svc)
	sess.mu.Lock()
	workdir := sess.row.Workdir
	kernelID := sess.row.KernelSessionID
	sess.mu.Unlock()

	for _, cmd := range []string{"/new", "/compact", "/cwd " + t.TempDir()} {
		if err := svc.Handle(ctx, inbound(cmd)); err != nil {
			t.Fatal(err)
		}
		if got := fc.lastSent().Text; !strings.Contains(got, "还在执行") {
			t.Fatalf("%s reply = %q", cmd, got)
		}
		if got := queueLen(sess); got != 1 {
			t.Fatalf("%s changed queue len to %d", cmd, got)
		}
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.row.Workdir != workdir || sess.row.KernelSessionID != kernelID {
		t.Fatalf("rejected command mutated session: workdir=%q kernel=%q", sess.row.Workdir, sess.row.KernelSessionID)
	}
	if prompts := fakePrompts(fa); len(prompts) != 1 {
		t.Fatalf("prompts = %v", prompts)
	}
}

func TestScheduledPromptBusyDoesNotEnqueue(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("queued")); err != nil {
		t.Fatal(err)
	}
	fc.mu.Lock()
	sentBefore := len(fc.sent)
	fc.mu.Unlock()
	sess := sessionByKey(svc)
	before := queueLen(sess)

	err := svc.RunScheduledPrompt(ctx, "feishu", "ou_1", "chat_1", "", "scheduled")
	if !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("RunScheduledPrompt err = %v, want ErrSessionBusy", err)
	}
	if got := queueLen(sess); got != before {
		t.Fatalf("scheduled prompt changed queue len from %d to %d", before, got)
	}
	fc.mu.Lock()
	after := len(fc.sent)
	fc.mu.Unlock()
	if after != sentBefore {
		t.Fatalf("scheduled busy prompt sent chat messages: %v", fakeSentTexts(fc)[sentBefore:])
	}
	if prompts := fakePrompts(fa); len(prompts) != 1 {
		t.Fatalf("prompts = %v", prompts)
	}
}
