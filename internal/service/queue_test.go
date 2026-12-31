package service

import (
	"context"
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
