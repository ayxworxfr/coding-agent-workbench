package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
	"github.com/ayxworxfr/coding-agent-workbench/internal/render"
	"github.com/ayxworxfr/coding-agent-workbench/internal/store"
)

func (s *Service) handlePrompt(ctx context.Context, in domain.Inbound, text string) error {
	sess, err := s.sessionFor(ctx, in)
	if err != nil {
		s.send(ctx, in, "创建会话失败: "+err.Error())
		return nil
	}

	sess.mu.Lock()
	if sess.run != nil || sess.starting {
		sess.mu.Unlock()
		s.send(ctx, in, "上一轮还在执行。先发送 /stop，或等待完成。")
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

	if kernelID == "" {
		created, err := s.agent.CreateSession(ctx, titleFor(in, text), workdir)
		if err != nil {
			s.send(ctx, in, "创建内核会话失败: "+err.Error())
			return nil
		}
		kernelID = created.ID
		if err := s.setKernel(ctx, sess, kernelID); err != nil {
			s.send(ctx, in, "保存内核会话失败: "+err.Error())
			return nil
		}
	}
	s.clearOrphanForms(ctx, kernelID)

	run := &runState{
		id:        uuid.NewString(),
		sessionID: sessionID,
		session:   sess,
		status:    "running",
		started:   time.Now(),
		dirty:     true,
		done:      make(chan struct{}),
	}
	if err := s.store.CreateRun(ctx, store.Run{
		ID:        run.id,
		SessionID: sessionID,
		Status:    "running",
		StartedAt: run.started,
	}); err != nil {
		s.send(ctx, in, "记录任务失败: "+err.Error())
		return nil
	}

	sess.mu.Lock()
	sess.run = run
	sess.mu.Unlock()

	ch, err := s.channel(in.Platform)
	if err != nil {
		s.finishRun(ctx, sess, run, "error", err.Error())
		return err
	}
	ref, err := ch.Send(ctx, domain.ChatRef{Platform: in.Platform, ChatID: in.ChatID, ThreadID: in.ThreadID},
		domain.Outbound{Title: "⏳ 执行中", Tone: domain.ToneRunning, Text: "已收到，正在处理…", Markdown: true})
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

	go s.flushLoop(ctx, run)
	go s.runTimeout(ctx, run)

	if err := s.agent.Prompt(ctx, kernelID, text); err != nil {
		s.finishRun(ctx, sess, run, "error", "提交任务失败: "+err.Error())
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
	sess.run = nil
	close(run.done)
	sess.mu.Unlock()

	if hasMsg {
		updateCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		s.update(updateCtx, ref, out)
		cancel()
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

func (s *Service) stopRun(ctx context.Context, sess *sessionState, run *runState) {
	kernelID := ""
	sess.mu.Lock()
	kernelID = sess.row.KernelSessionID
	sess.mu.Unlock()
	abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	_ = s.agent.Abort(abortCtx, kernelID)
	cancel()
	s.finishRun(ctx, sess, run, "aborted", "已被用户停止")
}

func buildOutbound(run *runState) domain.Outbound {
	title, tone := statusTitle(run.status)
	body := strings.TrimSpace(run.text)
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
	footer := ""
	if run.final {
		if elapsed := time.Since(run.started).Round(time.Second); elapsed >= time.Second {
			footer = "用时 " + elapsed.String()
		}
	}
	return domain.Outbound{
		Title:     title,
		Tone:      tone,
		Text:      body,
		Tools:     tools,
		ToolCount: total,
		Footer:    footer,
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

func statusTitle(status string) (string, domain.Tone) {
	switch status {
	case "done":
		return "✅ 已完成", domain.ToneSuccess
	case "aborted":
		return "⛔ 已停止", domain.ToneMuted
	case "error":
		return "❌ 执行失败", domain.ToneError
	case "timeout":
		return "⌛ 执行超时", domain.ToneWarning
	default:
		return "⏳ 执行中", domain.ToneRunning
	}
}
