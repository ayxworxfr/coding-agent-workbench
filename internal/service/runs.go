package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
	"github.com/ayxworxfr/coding-agent-workbench/internal/render"
	"github.com/ayxworxfr/coding-agent-workbench/internal/store"
)

// ErrSessionBusy means the target session already has an active turn (or is
// compacting); scheduled prompts use it to retry instead of reporting success.
var ErrSessionBusy = errors.New("session busy")

type promptOrigin int

const (
	promptFromUser promptOrigin = iota
	promptFromSendFileRetry
	promptFromScheduler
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
	s.send(ctx, in, msg)
	return nil
}

func (s *Service) startPrompt(ctx context.Context, in domain.Inbound, text string, origin promptOrigin) error {
	sess, err := s.sessionFor(ctx, in)
	if err != nil {
		return s.promptFailed(ctx, in, origin, "创建会话失败: "+err.Error(), err)
	}

	sess.mu.Lock()
	if sess.run != nil || sess.starting {
		busySession := sess.row.ID
		sess.mu.Unlock()
		switch origin {
		case promptFromScheduler:
			return ErrSessionBusy
		case promptFromSendFileRetry:
			s.log.Info("send-file retry skipped: session busy", "session", busySession)
		default:
			s.send(ctx, in, "上一轮还在执行。先发送 /stop，或等待完成。")
		}
		return nil
	}
	if sess.isCompacting() {
		busySession := sess.row.ID
		sess.mu.Unlock()
		switch origin {
		case promptFromScheduler:
			return ErrSessionBusy
		case promptFromSendFileRetry:
			s.log.Info("send-file retry skipped: session compacting", "session", busySession)
		default:
			s.send(ctx, in, "正在压缩上下文，请稍候再发送。")
		}
		return nil
	}
	sess.starting = true
	sessionID := sess.row.ID
	kernelID := sess.row.KernelSessionID
	workdir := sess.row.Workdir
	sess.mu.Unlock()
	defer func() {
		sess.mu.Lock()
		sess.starting = false
		sess.mu.Unlock()
	}()

	savedFiles, err := s.saveInboundFiles(ctx, workdir, in.Files)
	if err != nil {
		return s.promptFailed(ctx, in, origin, "接收文件失败: "+err.Error(), err)
	}
	promptText := buildPromptText(workdir, text, savedFiles)
	titleText := text
	if origin == promptFromSendFileRetry {
		titleText = "文件发送重试"
	}
	if strings.TrimSpace(titleText) == "" && len(savedFiles) > 0 {
		titleText = "查看文件 " + savedFiles[0].Name
	}

	if kernelID == "" {
		created, err := s.agent.CreateSession(ctx, titleFor(in, titleText), workdir)
		if err != nil {
			return s.promptFailed(ctx, in, origin, "创建内核会话失败: "+err.Error(), err)
		}
		kernelID = created.ID
		if err := s.setKernel(ctx, sess, kernelID); err != nil {
			return s.promptFailed(ctx, in, origin, "保存内核会话失败: "+err.Error(), err)
		}
	}
	s.clearOrphanForms(ctx, kernelID)
	s.loadModels(ctx)

	run := &runState{
		id:        uuid.NewString(),
		sessionID: sessionID,
		session:   sess,
		status:    "running",
		started:   time.Now(),
		dirty:     true,
		done:      make(chan struct{}),
		autoRetry: origin == promptFromSendFileRetry,
	}
	if err := s.store.CreateRun(ctx, store.Run{
		ID:        run.id,
		SessionID: sessionID,
		Status:    "running",
		StartedAt: run.started,
	}); err != nil {
		return s.promptFailed(ctx, in, origin, "记录任务失败: "+err.Error(), err)
	}

	sess.mu.Lock()
	sess.run = run
	initialTitle, initialTone := buildTitle("running", usageStatsFor(sess, nil))
	sess.mu.Unlock()

	ch, err := s.channel(in.Platform)
	if err != nil {
		s.finishRun(ctx, sess, run, "error", err.Error())
		return err
	}
	progressText := "已收到，正在处理…"
	if origin == promptFromSendFileRetry {
		progressText = "文件路径有误，正在自动修正…"
	}
	ref, err := ch.Send(ctx, domain.ChatRef{Platform: in.Platform, ChatID: in.ChatID, ThreadID: in.ThreadID},
		domain.Outbound{Title: initialTitle, Tone: initialTone, Text: progressText, Markdown: true})
	if err != nil {
		s.finishRun(ctx, sess, run, "error", "发送消息失败: "+err.Error())
		return err
	}
	sess.mu.Lock()
	run.message = ref
	run.hasMsg = true
	run.dirty = false
	sess.mu.Unlock()
	s.logRun(run, "run.started", "platform", in.Platform)

	// Capture the cumulative session cost before this prompt. The run cost is
	// the difference between the latest total and this baseline. The kernel
	// reports usage for calls made before the prompt (session title, earlier
	// turns), so this must happen before Prompt. The session model also comes
	// from here; a null model is left for the first step to fill in.
	baseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	usage, usageErr := s.agent.SessionInfo(baseCtx, kernelID)
	cancel()
	if usageErr != nil {
		s.log.Debug("session usage baseline unavailable", "kernel_session", kernelID, "error", usageErr)
	} else {
		info := s.lookupModel(usage.Model)
		sess.mu.Lock()
		run.costBase = usage.Cost
		run.costBaseKnown = true
		sess.usage = usage
		sess.usageKnown = true
		if !usage.Model.Empty() {
			sess.modelRef = usage.Model
			sess.modelName = info.name
			sess.contextMax = info.contextLimit
			sess.free = info.free
		}
		run.dirty = true
		sess.mu.Unlock()
	}

	go s.flushLoop(ctx, run)
	go s.runTimeout(ctx, run)

	if err := s.agent.Prompt(ctx, agent.Session{ID: kernelID, Directory: workdir}, promptText); err != nil {
		msg := "提交任务失败: " + err.Error()
		s.finishRun(ctx, sess, run, "error", msg)
		if origin == promptFromScheduler {
			return errors.New(msg)
		}
		return nil
	}
	return nil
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
	run.final = true
	run.status = status
	if errText != "" {
		run.errText = errText
	}
	run.dirty = true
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

func (s *Service) stopRun(ctx context.Context, sess *sessionState, run *runState) error {
	kernelID := ""
	sess.mu.Lock()
	kernelID = sess.row.KernelSessionID
	sess.mu.Unlock()
	abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	err := s.agent.Abort(abortCtx, kernelID)
	cancel()
	if err != nil {
		// Do not claim the run stopped or release the session: the kernel may
		// still be executing and billing. Keep the run active so its eventual
		// idle/timeout event can close it, and let the user retry /stop.
		s.log.Warn("abort kernel session failed", "run", run.id, "kernel_session", kernelID, "error", err)
		return err
	}
	s.finishRun(ctx, sess, run, "aborted", "已被用户停止")
	return nil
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
