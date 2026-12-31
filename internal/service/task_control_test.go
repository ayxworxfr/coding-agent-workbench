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
	res, err := svc.SendToTask(ctx, 0, taskIDFor(target.row.ID), "跨会话任务")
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
	res, err := svc.SendToTask(ctx, 0, taskIDFor(sess.row.ID), "补充要求")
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
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	sess := sessionByKey(svc)
	for i := 0; i < maxQueuedPrompts; i++ {
		if _, err := svc.SendToTask(ctx, 0, taskIDFor(sess.row.ID), "queued"); err != nil {
			t.Fatalf("queue %d: %v", i, err)
		}
	}
	if _, err := svc.SendToTask(ctx, 0, taskIDFor(sess.row.ID), "overflow"); !errors.Is(err, ErrTaskQueueFull) {
		t.Fatalf("overflow err = %v, want ErrTaskQueueFull", err)
	}
	if queueLen(sess) != maxQueuedPrompts {
		t.Fatalf("queue len = %d", queueLen(sess))
	}
	if prompts := fakePrompts(fa); len(prompts) != 1 {
		t.Fatalf("prompts = %v", prompts)
	}
	if !hasTextContaining(fakeSentTexts(fc), agentSourceMarker) {
		t.Fatalf("queue-full notice not tagged: %v", fakeSentTexts(fc))
	}
}

func TestSendToTaskCompacting(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	target := testTask(t, svc, ctx, "chat_ai_compacting")
	target.mu.Lock()
	target.compacting = true
	target.compactStartedAt = time.Now()
	target.mu.Unlock()
	if _, err := svc.SendToTask(ctx, 0, taskIDFor(target.row.ID), "hi"); !errors.Is(err, ErrTaskCompacting) {
		t.Fatalf("err = %v, want ErrTaskCompacting", err)
	}
	if !hasTextContaining(fakeSentTexts(fc), agentSourceMarker) {
		t.Fatalf("compacting notice not tagged: %v", fakeSentTexts(fc))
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
	if _, err := svc.SendToTask(ctx, 0, taskIDFor(archived.row.ID), "hi"); !errors.Is(err, ErrTaskArchived) {
		t.Fatalf("archived err = %v", err)
	}
	unreachable := testTask(t, svc, ctx, "chat_ai_unreachable")
	fc.sendErr = errors.New("bot was kicked")
	if _, err := svc.SendToTask(ctx, 0, taskIDFor(unreachable.row.ID), "hi"); !errors.Is(err, ErrTaskUnreachable) {
		t.Fatalf("unreachable err = %v", err)
	}
	if prompts := fakePrompts(fa); len(prompts) != 0 {
		t.Fatalf("unreachable prompt reached kernel: %v", prompts)
	}
	if _, err := svc.SendToTask(ctx, 0, taskIDFor(unreachable.row.ID), "again"); !errors.Is(err, ErrTaskUnreachable) {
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
	if _, err := svc.SendToTask(ctx, 0, taskIDFor(target.row.ID), "from ai"); err != nil {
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
	if _, err := svc.SendToTask(ctx, 0, taskIDFor(sess.row.ID), "queued ai"); err != nil {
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

func TestStopTaskReusesConfirmedStop(t *testing.T) {
	svc, fa, _, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	sess := sessionByKey(svc)
	if _, err := svc.SendToTask(ctx, 0, taskIDFor(sess.row.ID), "queued"); err != nil {
		t.Fatal(err)
	}
	res, err := svc.StopTask(ctx, taskIDFor(sess.row.ID))
	if err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	if !res.Stopped || !res.KernelConfirmed || res.Cleared != 1 {
		t.Fatalf("stop result = %+v", res)
	}
	if len(fa.aborts) != 1 || fa.aborts[0] != "ses_1" {
		t.Fatalf("aborts = %v", fa.aborts)
	}
	sess.mu.Lock()
	run := sess.run
	sess.mu.Unlock()
	if run != nil || queueLen(sess) != 0 {
		t.Fatalf("stop did not finish run/clear queue: run=%v queue=%d", run, queueLen(sess))
	}
}

func TestStopTaskAbortUnconfirmedFails(t *testing.T) {
	svc, fa, _, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	sess := sessionByKey(svc)
	if _, err := svc.SendToTask(ctx, 0, taskIDFor(sess.row.ID), "queued"); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	fa.abortErr = errors.New("kernel timeout")
	fa.mu.Unlock()
	res, err := svc.StopTask(ctx, taskIDFor(sess.row.ID))
	if !errors.Is(err, ErrTaskStopUnconfirmed) {
		t.Fatalf("err = %v, want ErrTaskStopUnconfirmed", err)
	}
	if res != (StopResult{}) {
		t.Fatalf("unconfirmed stop returned result: %+v", res)
	}
	sess.mu.Lock()
	active := sess.run != nil && !sess.run.final
	sess.mu.Unlock()
	if !active || queueLen(sess) != 1 {
		t.Fatalf("unconfirmed stop changed state: active=%v queue=%d", active, queueLen(sess))
	}
}

func TestStopTaskWhileStartingFails(t *testing.T) {
	svc, _, _, ctx := newTestService(t)
	target := testTask(t, svc, ctx, "chat_stop_starting")
	target.mu.Lock()
	target.starting = true
	target.mu.Unlock()
	if _, err := svc.StopTask(ctx, taskIDFor(target.row.ID)); !errors.Is(err, ErrTaskStopUnconfirmed) {
		t.Fatalf("err = %v, want ErrTaskStopUnconfirmed", err)
	}
	target.mu.Lock()
	starting := target.starting
	target.mu.Unlock()
	if !starting {
		t.Fatal("starting flag changed by failed stop")
	}
}

func TestArchiveTaskRejectsBusyAndHidesList(t *testing.T) {
	svc, _, _, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	sess := sessionByKey(svc)
	id := taskIDFor(sess.row.ID)
	if _, err := svc.ArchiveTask(ctx, id); !errors.Is(err, ErrTaskBusy) {
		t.Fatalf("archive active err = %v", err)
	}
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventTextDelta, SessionID: "ses_1", Delta: "done"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})
	res, err := svc.ArchiveTask(ctx, id)
	if err != nil || !res.Archived {
		t.Fatalf("archive = %+v err=%v", res, err)
	}
	row, err := svc.store.GetSessionByID(ctx, sess.row.ID)
	if err != nil || row.ArchivedAt == nil {
		t.Fatalf("archived row = %+v err=%v", row, err)
	}
	list, err := svc.ListTasks(ctx, TaskFilter{State: "all"})
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range list.Tasks {
		if task.TaskID == id {
			t.Fatalf("archived task in default list: %+v", task)
		}
	}
	all, err := svc.ListTasks(ctx, TaskFilter{State: "all", IncludeArchived: true})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, task := range all.Tasks {
		if task.TaskID == id {
			found = true
		}
	}
	if !found {
		t.Fatalf("archived task missing with include_archived: %+v", all.Tasks)
	}
	if _, err := svc.SendToTask(ctx, 0, id, "hi"); !errors.Is(err, ErrTaskArchived) {
		t.Fatalf("send archived err = %v", err)
	}
	if again, err := svc.ArchiveTask(ctx, id); err != nil || !again.Archived {
		t.Fatalf("idempotent archive = %+v err=%v", again, err)
	}

	queued := testTask(t, svc, ctx, "chat_archive_queue")
	queued.mu.Lock()
	queued.queue.push(promptJob{titleText: "q"})
	queued.mu.Unlock()
	if _, err := svc.ArchiveTask(ctx, taskIDFor(queued.row.ID)); !errors.Is(err, ErrTaskBusy) {
		t.Fatalf("archive queued err = %v", err)
	}
}

func TestSendToTaskTransientSendFailureNotUnreachable(t *testing.T) {
	svc, _, fc, ctx := newTestService(t)
	target := testTask(t, svc, ctx, "chat_ai_transient")
	fc.sendErr = errors.New("telegram is not connected yet")
	if _, err := svc.SendToTask(ctx, 0, taskIDFor(target.row.ID), "hi"); err == nil || errors.Is(err, ErrTaskUnreachable) {
		t.Fatalf("transient err = %v", err)
	}
	list, err := svc.ListTasks(ctx, TaskFilter{State: "all"})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, task := range list.Tasks {
		if task.TaskID == taskIDFor(target.row.ID) {
			found = true
		}
	}
	if !found {
		t.Fatalf("transient failure hid task: %+v", list.Tasks)
	}
	fc.mu.Lock()
	fc.sendErr = nil
	fc.mu.Unlock()
	if _, err := svc.SendToTask(ctx, 0, taskIDFor(target.row.ID), "hi again"); err != nil {
		t.Fatalf("retry after transient failure: %v", err)
	}
}

func TestSendToTaskRejectsWhileArchiving(t *testing.T) {
	svc, _, _, ctx := newTestService(t)
	target := testTask(t, svc, ctx, "chat_ai_archiving")
	target.mu.Lock()
	target.archiving = true
	target.mu.Unlock()
	if _, err := svc.SendToTask(ctx, 0, taskIDFor(target.row.ID), "hi"); !errors.Is(err, ErrTaskArchived) {
		t.Fatalf("err = %v, want ErrTaskArchived", err)
	}
}

func TestSendToTaskRejectsSelf(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("first")); err != nil {
		t.Fatal(err)
	}
	sess := sessionByKey(svc)
	id := taskIDFor(sess.row.ID)
	beforePrompts := len(fakePrompts(fa))
	beforeSent := len(fakeSentTexts(fc))
	if _, err := svc.SendToTask(ctx, sess.row.ID, id, "self loop"); !errors.Is(err, ErrTaskSelf) {
		t.Fatalf("err = %v, want ErrTaskSelf", err)
	}
	if queueLen(sess) != 0 {
		t.Fatalf("self send queued: %d", queueLen(sess))
	}
	if got := len(fakePrompts(fa)); got != beforePrompts {
		t.Fatalf("self send started prompt: %v", fakePrompts(fa))
	}
	if got := len(fakeSentTexts(fc)); got != beforeSent {
		t.Fatalf("self send posted message: %v", fakeSentTexts(fc))
	}
}
