package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

func TestSendToTaskStartsIdleTask(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	target := testTask(t, svc, ctx, "chat_ai_idle")
	res, err := svc.SendToTask(ctx, taskIDFor(target.row.ID), "跨会话任务")
	if err != nil {
		t.Fatalf("SendToTask: %v", err)
	}
	if res.TaskID != taskIDFor(target.row.ID) {
		t.Fatalf("result = %+v", res)
	}
	prompts := fakePrompts(fa)
	if len(prompts) != 1 || !strings.Contains(prompts[0], "跨会话任务") {
		t.Fatalf("prompts = %v", prompts)
	}
	if !hasTextContaining(fakeSentTexts(fc), "【AI 转达】") {
		t.Fatalf("progress message not tagged: %v", fakeSentTexts(fc))
	}
}

func TestSendToTaskQueuesWhenBusy(t *testing.T) {
	svc, fa, _, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	sess := sessionByKey(svc)
	if sess == nil {
		t.Fatal("missing session")
	}
	res, err := svc.SendToTask(ctx, taskIDFor(sess.row.ID), "补充要求")
	if err != nil {
		t.Fatalf("SendToTask: %v", err)
	}
	if res.Queued != 1 || queueLen(sess) != 1 {
		t.Fatalf("queued result=%+v queue=%d", res, queueLen(sess))
	}
	if prompts := fakePrompts(fa); len(prompts) != 1 {
		t.Fatalf("busy prompt started a second run: %v", prompts)
	}
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventTextDelta, SessionID: "ses_1", Delta: "done"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})
	waitFor(t, 2*time.Second, func() bool {
		prompts := fakePrompts(fa)
		return len(prompts) == 2 && strings.Contains(prompts[1], "补充要求")
	})
}

func TestSendToTaskQueueFull(t *testing.T) {
	svc, fa, _, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	sess := sessionByKey(svc)
	for i := 0; i < maxQueuedPrompts; i++ {
		if _, err := svc.SendToTask(ctx, taskIDFor(sess.row.ID), "queued"); err != nil {
			t.Fatalf("queue %d: %v", i, err)
		}
	}
	if _, err := svc.SendToTask(ctx, taskIDFor(sess.row.ID), "overflow"); !errors.Is(err, ErrTaskQueueFull) {
		t.Fatalf("overflow err = %v, want ErrTaskQueueFull", err)
	}
	if queueLen(sess) != maxQueuedPrompts {
		t.Fatalf("queue len = %d", queueLen(sess))
	}
	if prompts := fakePrompts(fa); len(prompts) != 1 {
		t.Fatalf("prompts = %v", prompts)
	}
}

func TestSendToTaskCompacting(t *testing.T) {
	svc, fa, _, ctx := newTestService(t)
	target := testTask(t, svc, ctx, "chat_ai_compacting")
	target.mu.Lock()
	target.compacting = true
	target.compactStartedAt = time.Now()
	target.mu.Unlock()
	if _, err := svc.SendToTask(ctx, taskIDFor(target.row.ID), "hi"); !errors.Is(err, ErrTaskCompacting) {
		t.Fatalf("err = %v, want ErrTaskCompacting", err)
	}
	if queueLen(target) != 0 || len(fakePrompts(fa)) != 0 {
		t.Fatalf("compacting task changed: queue=%d prompts=%v", queueLen(target), fakePrompts(fa))
	}
}

func TestSendToTaskRejectsArchivedAndUnreachable(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	archived := testTask(t, svc, ctx, "chat_ai_archived")
	if err := svc.store.ArchiveSession(ctx, archived.row.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SendToTask(ctx, taskIDFor(archived.row.ID), "hi"); !errors.Is(err, ErrTaskArchived) {
		t.Fatalf("archived err = %v", err)
	}
	unreachable := testTask(t, svc, ctx, "chat_ai_unreachable")
	fc.sendErr = errors.New("bot was kicked")
	if _, err := svc.SendToTask(ctx, taskIDFor(unreachable.row.ID), "hi"); !errors.Is(err, ErrTaskUnreachable) {
		t.Fatalf("unreachable err = %v", err)
	}
	if prompts := fakePrompts(fa); len(prompts) != 0 {
		t.Fatalf("unreachable prompt reached kernel: %v", prompts)
	}
	if _, err := svc.SendToTask(ctx, taskIDFor(unreachable.row.ID), "again"); !errors.Is(err, ErrTaskUnreachable) {
		t.Fatalf("second unreachable err = %v", err)
	}
	list, err := svc.ListTasks(ctx, TaskFilter{State: "all", IncludeArchived: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range list.Tasks {
		if task.TaskID == taskIDFor(unreachable.row.ID) {
			t.Fatalf("unreachable task still listed: %+v", task)
		}
	}
}

func TestAgentOriginMessagesTagged(t *testing.T) {
	svc, _, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("human message")); err != nil {
		t.Fatal(err)
	}
	for _, text := range fakeSentTexts(fc) {
		if strings.Contains(text, "【AI 转达】") {
			t.Fatalf("human message tagged: %q", text)
		}
	}
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventTextDelta, SessionID: "ses_1", Delta: "answer"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})
	target := testTask(t, svc, ctx, "chat_ai_tagged")
	if _, err := svc.SendToTask(ctx, taskIDFor(target.row.ID), "from ai"); err != nil {
		t.Fatal(err)
	}
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventTextDelta, SessionID: "ses_2", Delta: "ai answer"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_2"})
	waitFor(t, 2*time.Second, func() bool {
		return hasTextContaining(fakeUpdatedTexts(fc), "【AI 转达】")
	})
	if !hasTextContaining(fakeUpdatedTexts(fc), "ai answer") {
		t.Fatalf("updated texts = %v", fakeUpdatedTexts(fc))
	}
}

func TestSendToTaskQueuedJobClearedByStop(t *testing.T) {
	svc, fa, _, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	sess := sessionByKey(svc)
	if _, err := svc.SendToTask(ctx, taskIDFor(sess.row.ID), "queued ai"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, domain.Inbound{
		Kind: domain.InboundMessage, Platform: domain.PlatformFeishu,
		EventID: "stop-ai-queue", UserID: "ou_1", ChatID: "chat_1", Text: "/stop",
	}); err != nil {
		t.Fatal(err)
	}
	if queueLen(sess) != 0 {
		t.Fatalf("queue not cleared by /stop: %d", queueLen(sess))
	}
	if prompts := fakePrompts(fa); len(prompts) != 1 {
		t.Fatalf("queued prompt started after stop: %v", prompts)
	}
}
