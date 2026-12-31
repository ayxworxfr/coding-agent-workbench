package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
	"github.com/ayxworxfr/coding-agent-workbench/internal/render"
	"github.com/ayxworxfr/coding-agent-workbench/internal/store"
)

// ErrSessionBusy means the target session already has an active turn, queued
// prompts, or compaction; scheduled prompts retry instead of reporting success.
var ErrSessionBusy = errors.New("session busy")

// errStopStarting reports that /stop arrived while a launch owned the session
// and no run exists yet. The queue must be left intact.
var errStopStarting = errors.New("任务正在启动，稍后再发送 /stop。")

type promptOrigin int

const (
	promptFromUser promptOrigin = iota
	promptFromSendFileRetry
	promptFromScheduler
	promptFromAgent
)

// RunScheduledPrompt starts a scheduled prompt in the target chat through the
// active agent backend. The scheduler calls this directly instead of going
// through a channel callback, so no event ID or user whitelist check applies.
func (s *Service) RunScheduledPrompt(ctx context.Context, platform, userID, chatID, threadID, text string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("scheduled prompt is empty")
	}
	if platform == "" || userID == "" || chatID == "" {
		return errors.New("scheduled prompt requires platform, user_id and chat_id")
	}
	if _, ok := s.channels[domain.Platform(platform)]; !ok {
		return fmt.Errorf("channel %s is not configured", platform)
	}
	in := domain.Inbound{
		Platform: domain.Platform(platform),
		UserID:   userID,
		ChatID:   chatID,
		ThreadID: threadID,
	}
	err := s.startPrompt(ctx, in, text, promptFromScheduler)
	if err != nil && !errors.Is(err, ErrSessionBusy) {
		sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		s.send(sendCtx, in, "⏰ 定时任务失败: "+err.Error())
		cancel()
	}
	return err
}

func (s *Service) handlePrompt(ctx context.Context, in domain.Inbound, text string) error {
	return s.startPrompt(ctx, in, text, promptFromUser)
}

// promptFailed reports a startup failure to the user for interactive prompts
// and returns it to callers for scheduled prompts, so the scheduler records
// failed instead of silently marking a task ok.
func (s *Service) promptFailed(ctx context.Context, in domain.Inbound, origin promptOrigin, msg string, cause error) error {
	if origin == promptFromScheduler {
		if cause != nil {
			return fmt.Errorf("%s: %w", msg, cause)
		}
		return errors.New(msg)
	}
	notice := msg
	if origin == promptFromAgent {
		notice = agentSourceMarker + " " + msg
	}
	s.send(ctx, in, notice)
	if origin == promptFromAgent {
		if cause != nil {
			return fmt.Errorf("%s: %w", msg, cause)
		}
		return errors.New(msg)
	}
	return nil
}

func (s *Service) startPrompt(ctx context.Context, in domain.Inbound, text string, origin promptOrigin) error {
	sess, err := s.sessionFor(ctx, in)
	if err != nil {
		return s.promptFailed(ctx, in, origin, "创建会话失败: "+err.Error(), err)
	}
	s.clearUnreachable(sess.row.ID)

	sess.mu.Lock()
	if sess.archiving {
		sess.mu.Unlock()
		if origin == promptFromAgent {
			return ErrTaskArchived
		}
		s.send(ctx, in, "任务正在归档，请稍后再试。")
		return nil
	}
	if origin == promptFromAgent && sess.row.ArchivedAt != nil {
		sess.mu.Unlock()
		return ErrTaskArchived
	}
	if sess.isCompacting() {
		sessionID := sess.row.ID
		sess.mu.Unlock()
		return s.compactingPrompt(ctx, in, origin, sessionID)
	}
	// Reserve an idle session before downloading files or building the job.
	// This keeps /cwd, /compact and scheduled prompts from changing the
	// workdir or jumping ahead while the job is being prepared.
	if sess.run == nil && !sess.starting && !sess.stopPending && sess.queue.len() == 0 && sess.preparing == 0 {
		sess.starting = true
		sess.mu.Unlock()
		return s.prepareAndLaunch(ctx, sess, in, text, origin)
	}
	if origin == promptFromScheduler {
		sess.mu.Unlock()
		return ErrSessionBusy
	}
	if origin == promptFromSendFileRetry {
		sessionID := sess.row.ID
		sess.mu.Unlock()
		s.log.Info("send-file retry skipped: session busy", "session", sessionID)
		return nil
	}
	sess.preparing++
	sessionID := sess.row.ID
	sess.mu.Unlock()

	job, err := s.preparePrompt(ctx, sess, in, text, origin)
	sess.mu.Lock()
	sess.preparing--
	if err != nil {
		sess.mu.Unlock()
		s.pumpQueue(s.serviceContext(), sess)
		return s.promptFailed(ctx, in, origin, "接收文件失败: "+err.Error(), err)
	}
	if sess.isCompacting() {
		sess.mu.Unlock()
		s.pumpQueue(s.serviceContext(), sess)
		return s.compactingPrompt(ctx, in, origin, sessionID)
	}
	if sess.run == nil && !sess.starting && !sess.stopPending && sess.queue.len() == 0 && sess.preparing == 0 {
		sess.starting = true
		sess.mu.Unlock()
		s.notePromptAccepted(ctx, sess, job.titleText)
		return s.launchPrompt(ctx, sess, job)
	}
	if sess.queue.len() >= maxQueuedPrompts {
		sess.mu.Unlock()
		s.pumpQueue(s.serviceContext(), sess)
		notice := queueFullNotice()
		if origin == promptFromAgent {
			notice = agentSourceMarker + " " + notice
		}
		s.send(ctx, in, notice)
		if origin == promptFromAgent {
			return ErrTaskQueueFull
		}
		return nil
	}
	job.queuedAt = time.Now()
	sess.queue.push(job)
	position := sess.queue.len()
	sess.mu.Unlock()

	s.notePromptAccepted(ctx, sess, job.titleText)
	ack := queueAck(position)
	if origin == promptFromAgent {
		ack = agentSourceMarker + " " + ack
	}
	s.send(ctx, in, ack)
	s.pumpQueue(s.serviceContext(), sess)
	return nil
}

func (s *Service) prepareAndLaunch(ctx context.Context, sess *sessionState, in domain.Inbound, text string, origin promptOrigin) error {
	job, err := s.preparePrompt(ctx, sess, in, text, origin)
	if err != nil {
		sess.mu.Lock()
		sess.starting = false
		sess.mu.Unlock()
		s.pumpQueue(s.serviceContext(), sess)
		return s.promptFailed(ctx, in, origin, "接收文件失败: "+err.Error(), err)
	}
	s.notePromptAccepted(ctx, sess, job.titleText)
	return s.launchPrompt(ctx, sess, job)
}

func titleFor(in domain.Inbound, text string) string {
	label := "飞书"
	if in.Platform == domain.PlatformTelegram {
		label = "Telegram"
	}
	text = strings.Join(strings.Fields(text), " ")
	return label + " · " + truncate(text, 48)
}

// clearOrphanForms interrupts a kernel session that is still waiting on a form
// whose owner died with a previous process. handlePrompt only runs when this
// session has no active run, so any pending form is stale. Interrupting the
// turn first matters: canceling just the form lets the kernel continue the
// queued prompt and ask again before the new prompt gets a chance to run.
func (s *Service) clearOrphanForms(ctx context.Context, kernelID string) {
	forms, err := s.agent.PendingForms(ctx, kernelID)
	if err != nil {
		if !errors.Is(err, agent.ErrFormUnsupported) {
			s.log.Warn("list pending forms failed", "kernel_session", kernelID, "error", err)
		}
		return
	}
	if len(forms) == 0 {
		return
	}

	abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	err = s.agent.Abort(abortCtx, kernelID)
	cancel()
	if err != nil {
		s.log.Warn("abort session with orphan forms failed", "kernel_session", kernelID, "error", err)
	}
	for _, form := range forms {
		cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		if err := s.agent.CancelForm(cancelCtx, kernelID, form.ID); err != nil {
			s.log.Warn("cancel orphan form failed", "form", form.ID, "error", err)
		}
		cancel()
	}
	s.log.Info("cleared orphan forms", "kernel_session", kernelID, "count", len(forms))
}

func (s *Service) flushLoop(ctx context.Context, run *runState) {
	interval := s.cfg.Workbench.StreamInterval
	if interval < 200*time.Millisecond {
		interval = 200 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-run.done:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.flushRun(ctx, run)
		}
	}
}

func (s *Service) flushRun(ctx context.Context, run *runState) {
	run.flushMu.Lock()
	defer run.flushMu.Unlock()

	sess := run.session
	sess.mu.Lock()
	if run.final || !run.dirty || !run.hasMsg {
		sess.mu.Unlock()
		return
	}
	run.dirty = false
	out := buildOutbound(run)
	ref := run.message
	sess.mu.Unlock()

	updateCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	s.update(updateCtx, ref, out)
}

func (s *Service) finishRun(ctx context.Context, sess *sessionState, run *runState, status, errText string) {
	run.flushMu.Lock()
	sess.mu.Lock()
	if run.final {
		sess.mu.Unlock()
		run.flushMu.Unlock()
		return
	}
	stopSteerTimerLocked(run)
	run.deferredTerminal = nil
	run.steerAwaiting = 0
	run.steerEarlyDelivered = 0
	run.final = true
	run.status = status
	if errText != "" {
		run.errText = errText
	}
	run.dirty = true
	sess.lastActivityAt = time.Now()
	out := buildOutbound(run)
	ref, hasMsg := run.message, run.hasMsg
	row := sess.row
	paths := extractSendFilePaths(run.text)
	sess.run = nil
	close(run.done)
	sess.mu.Unlock()

	if hasMsg {
		updateCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		updateErr := s.update(updateCtx, ref, out)
		cancel()
		if updateErr != nil {
			// The progress message may have been deleted or become uneditable
			// (rate limit, deleted message, oversized card). Deliver the final
			// state as a new message so the chat never stays on "processing".
			s.sendFinalFallback(ctx, row, out)
		}
	}
	run.flushMu.Unlock()

	storeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := s.store.FinishRun(storeCtx, run.id, status); err != nil {
		s.log.Warn("finish run in store failed", "run", run.id, "error", err)
	}
	cancel()
	s.cleanupApprovals(run)
	s.cleanupForms(run)
	s.logRun(run, "run.finished", "status", status)
	if len(paths) > 0 && status == "done" {
		go s.sendRunFiles(context.WithoutCancel(ctx), row, paths, !run.autoRetry)
	}
	s.pumpQueue(s.serviceContext(), sess)
}

// sendFinalFallback delivers a final outbound after the original message could
// not be edited. It first retries the full content as a new message; if that
// still fails (for example a channel-specific size limit), it sends a compact
// status notice so the terminal state reaches the user regardless.
func (s *Service) sendFinalFallback(ctx context.Context, row store.Session, out domain.Outbound) {
	platform := domain.Platform(row.Platform)
	ch := s.channels[platform]
	if ch == nil {
		return
	}
	chat := domain.ChatRef{Platform: platform, ChatID: row.ChatID, ThreadID: row.ThreadID}
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if _, err := ch.Send(sendCtx, chat, out); err == nil {
		s.log.Info("final update failed; sent as new message", "platform", platform)
		return
	} else {
		s.log.Warn("final fallback send failed", "platform", platform, "error", err)
	}
	compact := domain.Outbound{
		Title:    out.Title,
		Tone:     out.Tone,
		Text:     truncate(strings.TrimSpace(out.Text), 2000),
		Final:    true,
		Markdown: true,
	}
	if compact.Text == "" {
		compact.Text = "任务已结束。"
	}
	compactCtx, compactCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer compactCancel()
	if _, err := ch.Send(compactCtx, chat, compact); err != nil {
		s.log.Warn("compact final fallback send failed", "platform", platform, "error", err)
	}
}

func (s *Service) runTimeout(ctx context.Context, run *runState) {
	timeout := s.cfg.Workbench.RunTimeout
	if timeout <= 0 {
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-run.done:
		return
	case <-ctx.Done():
		return
	case <-timer.C:
		run.session.mu.Lock()
		kernelID := run.session.row.KernelSessionID
		run.session.mu.Unlock()
		abortCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = s.agent.Abort(abortCtx, kernelID)
		cancel()
		s.finishRun(ctx, run.session, run, "timeout", "执行超过 "+timeout.String()+"，已中止")
	}
}

func (s *Service) handleQuestion(ctx context.Context, sess *sessionState, run *runState, ev agent.Event) {
	sess.mu.Lock()
	if sess.run != run || run.final {
		sess.mu.Unlock()
		return
	}
	run.tools = append(run.tools, &toolLine{Tool: "question", Input: truncate(ev.Text, 500), Status: "waiting"})
	run.dirty = true
	chat := domain.ChatRef{Platform: domain.Platform(sess.row.Platform), ChatID: sess.row.ChatID, ThreadID: sess.row.ThreadID}
	sess.mu.Unlock()

	ch, err := s.channel(chat.Platform)
	if err == nil {
		_, _ = ch.Send(ctx, chat, domain.Outbound{
			Title:    "❓ 需要补充信息",
			Tone:     domain.ToneWarning,
			Text:     "Agent 请求交互输入，当前版本暂不支持自动回答。已取消该请求；请把需求写得更具体后重新发送。\n\n" + truncate(ev.Text, 800),
			Markdown: true,
		})
	}

	cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	cancelErr := s.agent.CancelForm(cancelCtx, ev.SessionID, ev.ID)
	cancel()

	sess.mu.Lock()
	if sess.run == run && !run.final {
		for i := len(run.tools) - 1; i >= 0; i-- {
			line := run.tools[i]
			if line.Status == "waiting" && line.Tool == "question" {
				line.Status = "denied"
				line.Error = "当前版本不支持交互输入"
				run.dirty = true
				break
			}
		}
	}
	sess.mu.Unlock()
	if cancelErr != nil {
		s.log.Warn("cancel form failed", "run", run.id, "form", ev.ID, "error", cancelErr)
	}
}

// stopSession implements /stop. It aborts the active run first and only
// clears queued prompts after the kernel confirms the abort; an unconfirmed
// abort preserves both the run and the queue.
type stopResult struct {
	stopped bool
	cleared int
}

// stopSession keeps the plan's (cleared, error) contract for callers that only
// need the queue count; commands use stopSessionResult to distinguish an idle
// session from one that actually aborted a run.
func (s *Service) stopSession(ctx context.Context, sess *sessionState) (int, error) {
	res, err := s.stopSessionResult(ctx, sess)
	return res.cleared, err
}

// stopSessionResult implements /stop. It aborts the active run first and only
// clears queued prompts after the kernel confirms the abort; an unconfirmed
// abort preserves both the run and the queue.
func (s *Service) stopSessionResult(ctx context.Context, sess *sessionState) (stopResult, error) {
	sess.mu.Lock()
	run := sess.run
	starting := sess.starting
	preparing := sess.preparing
	if run == nil {
		if starting || preparing > 0 {
			sess.mu.Unlock()
			return stopResult{}, errStopStarting
		}
		cleared := sess.queue.clear()
		sess.mu.Unlock()
		return stopResult{cleared: cleared}, nil
	}
	sess.stopPending = true
	kernelID := sess.row.KernelSessionID
	sess.mu.Unlock()

	abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	err := s.agent.Abort(abortCtx, kernelID)
	cancel()
	if err != nil {
		sess.mu.Lock()
		sess.stopPending = false
		if sess.run == run && !run.final {
			s.scheduleSteerGraceLocked(sess, run)
		}
		sess.mu.Unlock()
		s.pumpQueue(s.serviceContext(), sess)
		s.log.Warn("abort kernel session failed", "run", run.id, "kernel_session", kernelID, "error", err)
		return stopResult{}, err
	}

	sess.mu.Lock()
	cleared := sess.queue.clear()
	sess.stopPending = false
	stopSteerTimerLocked(run)
	run.deferredTerminal = nil
	active := sess.run == run && !run.final
	sess.mu.Unlock()
	if active {
		s.finishRun(ctx, sess, run, "aborted", "已被用户停止")
	}
	return stopResult{stopped: true, cleared: cleared}, nil
}

func buildOutbound(run *runState) domain.Outbound {
	stats := usageStatsFor(run.session, run)
	title, tone := buildTitle(run.status, stats)
	body := strings.TrimSpace(stripSendFileDirectives(run.text))
	if body == "" && run.status == "done" && len(extractSendFilePaths(run.text)) > 0 {
		body = "请查收文件。"
	}
	if run.errText != "" {
		if body != "" {
			body += "\n\n"
		}
		body += strings.TrimSpace(run.errText)
	}
	if body == "" && run.status == "running" {
		body = "正在处理…"
	}
	if run.agentOrigin {
		body = agentSourceMarker + "\n\n" + body
	}
	tools, total := toolViews(run.tools)
	return domain.Outbound{
		Title:     title,
		Tone:      tone,
		Text:      body,
		Tools:     tools,
		ToolCount: total,
		Footer:    buildFooter(run, stats),
		Final:     run.final,
		Markdown:  true,
	}
}

func toolViews(lines []*toolLine) ([]domain.ToolView, int) {
	const maxTools = 6
	total := len(lines)
	start := 0
	if total > maxTools {
		start = total - maxTools
	}
	views := make([]domain.ToolView, 0, total-start)
	for _, line := range lines[start:] {
		detail := ""
		if line.Status == "failed" {
			detail = oneLine(firstNonEmpty(line.Error, line.Output), 120)
		}
		views = append(views, domain.ToolView{
			Label:   render.ToolLabel(line.Tool),
			Summary: render.ToolSummary(line.Tool, firstNonEmpty(line.Input, line.Output)),
			Detail:  detail,
			Status:  toolStatus(line.Status),
		})
	}
	return views, total
}

func toolStatus(status string) domain.ToolStatus {
	switch status {
	case "done":
		return domain.ToolDone
	case "failed":
		return domain.ToolFailed
	case "waiting":
		return domain.ToolWaiting
	case "denied":
		return domain.ToolDenied
	default:
		return domain.ToolRunning
	}
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	return truncate(s, max)
}
