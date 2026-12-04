package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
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
		domain.Outbound{Text: "⏳ 已收到，正在执行…", Markdown: true})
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
			Text:     "❓ Agent 请求交互输入，当前版本暂不支持自动回答。已取消该请求；请把需求写得更具体后重新发送。\n\n" + truncate(ev.Text, 800),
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
	var b strings.Builder
	b.WriteString(statusTitle(run.status))
	if run.errText != "" {
		b.WriteString("\n")
		b.WriteString(run.errText)
	}
	if strings.TrimSpace(run.text) != "" {
		b.WriteString("\n\n")
		b.WriteString(strings.TrimSpace(run.text))
	} else if run.status == "running" {
		b.WriteString("\n正在处理…")
	}
	for _, t := range run.tools {
		b.WriteString("\n")
		b.WriteString(renderTool(t))
	}
	if run.final {
		elapsed := time.Since(run.started).Round(time.Second)
		if elapsed >= time.Second {
			fmt.Fprintf(&b, "\n\n用时 %s", elapsed)
		}
	}
	return domain.Outbound{
		Text:     truncate(b.String(), 6000),
		Markdown: true,
		Final:    run.final,
	}
}

func renderTool(t *toolLine) string {
	name := t.Tool
	if name == "" {
		name = "tool"
	}
	switch t.Status {
	case "done":
		if t.Output != "" {
			return "✅ " + name + ": " + oneLine(t.Output, 500)
		}
		return "✅ " + name
	case "failed":
		return "❌ " + name + ": " + oneLine(firstNonEmpty(t.Error, t.Output, "执行失败"), 500)
	case "waiting":
		return "🔐 " + name + " 等待审批: " + oneLine(t.Input, 300)
	case "denied":
		return "🚫 " + name + " 已拒绝"
	default:
		if t.Input != "" {
			return "⏳ " + name + ": " + oneLine(t.Input, 300)
		}
		return "⏳ " + name
	}
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	return truncate(s, max)
}

func statusTitle(status string) string {
	switch status {
	case "done":
		return "✅ 完成"
	case "aborted":
		return "⛔ 已停止"
	case "error":
		return "❌ 失败"
	case "timeout":
		return "⌛ 超时"
	default:
		return "⏳ 执行中"
	}
}

func approvalText(p domain.ApprovalPrompt) string {
	var b strings.Builder
	b.WriteString("🔐 需要审批\n")
	b.WriteString("工具: ")
	b.WriteString(p.Tool)
	if strings.TrimSpace(p.Summary) != "" {
		b.WriteString("\n")
		b.WriteString(p.Summary)
	}
	return b.String()
}
