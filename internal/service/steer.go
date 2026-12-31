package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

const (
	defaultSteerGrace   = 10 * time.Second
	steerRequestTimeout = 10 * time.Second
)

var errSteerStopped = errors.New("task stopped before steer was inserted")

type terminalState struct {
	status  string
	errText string
}

func stopSteerTimerLocked(run *runState) {
	if run.steerTimer != nil {
		run.steerTimer.Stop()
		run.steerTimer = nil
	}
}

func (run *runState) clearDeferredTerminalLocked() {
	run.deferredTerminal = nil
	stopSteerTimerLocked(run)
}

// steerPrompt handles /steer. An active run is steered in place; an idle
// session starts a normal prompt; a launching session or existing queue puts
// the supplement at the front so it runs before other queued work.
func (s *Service) steerPrompt(ctx context.Context, in domain.Inbound, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		s.send(ctx, in, "用法: /steer <内容>")
		return nil
	}
	sess, err := s.sessionFor(ctx, in)
	if err != nil {
		s.send(ctx, in, "初始化会话失败: "+err.Error())
		return nil
	}

	sess.mu.Lock()
	if sess.isCompacting() {
		sess.mu.Unlock()
		s.send(ctx, in, "正在压缩上下文，请稍候再发送。")
		return nil
	}
	if sess.stopPending {
		sess.mu.Unlock()
		s.send(ctx, in, "正在停止当前任务，补充消息未插入。")
		return nil
	}
	run := sess.run
	if run != nil && !run.final {
		sess.mu.Unlock()
		job, err := s.preparePrompt(ctx, sess, in, text, promptFromUser)
		if err != nil {
			s.send(ctx, in, "接收文件失败: "+err.Error())
			return nil
		}
		return s.steerActiveRun(ctx, in, sess, run, job)
	}
	if run == nil && !sess.starting && sess.queue.len() == 0 && sess.preparing == 0 {
		// Reserve the session before building the job so commands such as
		// /cwd and /compact cannot change the workdir underneath it.
		sess.starting = true
		sess.mu.Unlock()
		job, err := s.preparePrompt(ctx, sess, in, text, promptFromUser)
		if err != nil {
			sess.mu.Lock()
			sess.starting = false
			sess.mu.Unlock()
			s.pumpQueue(s.serviceContext(), sess)
			s.send(ctx, in, "接收文件失败: "+err.Error())
			return nil
		}
		return s.launchPrompt(ctx, sess, job)
	}
	sess.mu.Unlock()

	job, err := s.preparePrompt(ctx, sess, in, text, promptFromUser)
	if err != nil {
		s.send(ctx, in, "接收文件失败: "+err.Error())
		return nil
	}
	s.fallbackSteerToFront(ctx, in, sess, job, "当前任务正在启动")
	return nil
}

func steerFailureReason(err error) string {
	switch {
	case errors.Is(err, agent.ErrSteerUnsupported):
		return "当前后端不支持插入执行中的任务"
	case errors.Is(err, agent.ErrNoActiveTurn):
		return "当前任务已结束"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "插入超时"
	default:
		return "插入失败: " + oneLine(err.Error(), 120)
	}
}

func (s *Service) steerActiveRun(ctx context.Context, in domain.Inbound, sess *sessionState, run *runState, job promptJob) error {
	err := s.attemptSteer(ctx, sess, run, job)
	if err == nil {
		s.send(ctx, in, "已插入当前任务。")
		return nil
	}
	if errors.Is(err, errSteerStopped) {
		s.send(ctx, in, "任务已停止，补充消息未插入。")
		return nil
	}
	s.fallbackSteerToFront(ctx, in, sess, job, steerFailureReason(err))
	s.finishDeferredTerminal(sess, run)
	return nil
}

// attemptSteer tracks a backend steer call against the active run. The call
// happens outside sess.mu; the counters prevent a terminal event from closing
// the run while the kernel is still deciding when to deliver the message.
func (s *Service) attemptSteer(ctx context.Context, sess *sessionState, run *runState, job promptJob) error {
	steerer, ok := s.agent.(agent.Steerer)
	if !ok {
		return agent.ErrSteerUnsupported
	}

	sess.mu.Lock()
	if sess.run != run || run.final {
		err := steerEndedError(run)
		sess.mu.Unlock()
		return err
	}
	run.steerInFlight++
	kernelID := sess.row.KernelSessionID
	workdir := sess.row.Workdir
	taskID := taskIDFor(sess.row.ID)
	sess.mu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
	steerCtx, cancel := context.WithTimeout(ctx, steerRequestTimeout)
	err := steerer.Steer(steerCtx, agent.Session{ID: kernelID, Directory: workdir, TaskID: taskID}, job.promptText)
	cancel()

	sess.mu.Lock()
	run.steerInFlight--
	active := sess.run == run && !run.final
	if sess.stopPending {
		// A stop owns the session until Abort is confirmed or fails. Do not
		// report an inserted message or finalize a deferred terminal here.
		if run.steerInFlight == 0 {
			run.steerEarlyDelivered = 0
		}
		sess.mu.Unlock()
		return errSteerStopped
	}
	if err != nil {
		if run.steerInFlight == 0 {
			run.steerEarlyDelivered = 0
		}
		if !active {
			stopped := run.status == "aborted"
			sess.mu.Unlock()
			if stopped {
				return errSteerStopped
			}
			return err
		}
		// If a deferred terminal is waiting and no other steer is pending, the
		// caller queues this job at the front and then finishes that terminal.
		if run.deferredTerminal != nil && run.steerInFlight == 0 && run.steerAwaiting == 0 {
			sess.mu.Unlock()
			return err
		}
		s.scheduleSteerGraceLocked(sess, run)
		sess.mu.Unlock()
		return err
	}
	if !active {
		stopped := run.status == "aborted"
		sess.mu.Unlock()
		if stopped {
			return errSteerStopped
		}
		return fmt.Errorf("%w: run finished before steer was delivered", agent.ErrNoActiveTurn)
	}
	if run.steerEarlyDelivered > 0 {
		run.steerEarlyDelivered--
	} else {
		run.steerAwaiting++
	}
	s.scheduleSteerGraceLocked(sess, run)
	sess.mu.Unlock()
	return nil
}

func steerEndedError(run *runState) error {
	if run != nil && run.final && run.status == "aborted" {
		return errSteerStopped
	}
	return fmt.Errorf("%w: run is no longer active", agent.ErrNoActiveTurn)
}

// fallbackSteerToFront preserves a steer message that could not be injected.
// The queue cap still applies; a failed fallback tells the user instead of
// silently dropping the message.
func (s *Service) fallbackSteerToFront(ctx context.Context, in domain.Inbound, sess *sessionState, job promptJob, reason string) {
	sess.mu.Lock()
	if sess.stopPending {
		sess.mu.Unlock()
		s.send(ctx, in, "正在停止当前任务，补充消息未插入。")
		return
	}
	if sess.isCompacting() {
		sess.mu.Unlock()
		s.send(ctx, in, "正在压缩上下文，补充消息未插入。")
		return
	}
	if sess.queue.len() >= maxQueuedPrompts {
		sess.mu.Unlock()
		s.send(ctx, in, fmt.Sprintf("排队消息已达上限（%d 条），补充消息未能插入当前任务，请稍后重试。", maxQueuedPrompts))
		return
	}
	job.queuedAt = time.Now()
	sess.queue.pushFront(job)
	sess.mu.Unlock()

	s.send(ctx, in, fmt.Sprintf("未能插入当前任务（%s），已放到队首，当前任务结束后会优先处理。", reason))
	s.pumpQueue(s.serviceContext(), sess)
}

func (s *Service) finishDeferredTerminal(sess *sessionState, run *runState) {
	if run == nil {
		return
	}
	sess.mu.Lock()
	if sess.run != run || run.final || sess.stopPending || run.deferredTerminal == nil || run.steerInFlight > 0 || run.steerAwaiting > 0 {
		sess.mu.Unlock()
		return
	}
	term := *run.deferredTerminal
	run.deferredTerminal = nil
	stopSteerTimerLocked(run)
	sess.mu.Unlock()
	s.finishRun(s.serviceContext(), sess, run, term.status, term.errText)
}

// scheduleSteerGraceLocked arms the grace timer for a deferred terminal once
// no steer request is in flight. Caller holds sess.mu.
func (s *Service) scheduleSteerGraceLocked(sess *sessionState, run *runState) {
	if run.deferredTerminal == nil || run.steerInFlight > 0 || run.steerTimer != nil {
		return
	}
	delay := s.steerGrace
	if delay <= 0 {
		delay = defaultSteerGrace
	}
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		sess.mu.Lock()
		if run.steerTimer != timer {
			sess.mu.Unlock()
			return
		}
		run.steerTimer = nil
		if run.final || sess.run != run || sess.stopPending || run.deferredTerminal == nil || run.steerInFlight > 0 {
			sess.mu.Unlock()
			return
		}
		term := *run.deferredTerminal
		run.deferredTerminal = nil
		run.steerAwaiting = 0
		run.steerEarlyDelivered = 0
		sess.mu.Unlock()

		s.log.Warn("steer delivery grace expired", "run", run.id)
		s.finishRun(s.serviceContext(), sess, run, term.status, term.errText)
	})
	run.steerTimer = timer
}

func (s *Service) deferOrFinish(ctx context.Context, sess *sessionState, run *runState, status, errText string) {
	sess.mu.Lock()
	if sess.run != run || run.final {
		sess.mu.Unlock()
		return
	}
	if run.steerInFlight > 0 || run.steerAwaiting > 0 {
		run.deferredTerminal = &terminalState{status: status, errText: errText}
		s.scheduleSteerGraceLocked(sess, run)
		sess.mu.Unlock()
		return
	}
	sess.mu.Unlock()
	s.finishRun(ctx, sess, run, status, errText)
}
