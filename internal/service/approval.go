package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
	"github.com/ayxworxfr/coding-agent-workbench/internal/render"
	"github.com/ayxworxfr/coding-agent-workbench/internal/store"
)

func (s *Service) requestApproval(ctx context.Context, sess *sessionState, run *runState, perm agent.Permission) {
	id := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	prompt := domain.ApprovalPrompt{ID: id, Tool: perm.Tool, Summary: perm.Summary}

	sess.mu.Lock()
	if sess.run != run || run.final {
		sess.mu.Unlock()
		return
	}
	if line := existingToolLine(run, perm.CallID); line != nil {
		line.Tool = firstNonEmpty(perm.Tool, line.Tool)
		line.Input = perm.Summary
		line.Status = "waiting"
		line.Error = ""
		line.Output = ""
	} else {
		run.tools = append(run.tools, &toolLine{CallID: perm.CallID, Tool: firstNonEmpty(perm.Tool, "tool"), Input: perm.Summary, Status: "waiting"})
	}
	run.dirty = true
	chat := domain.ChatRef{Platform: domain.Platform(sess.row.Platform), ChatID: sess.row.ChatID, ThreadID: sess.row.ThreadID}
	sess.mu.Unlock()

	if err := s.store.CreateApproval(ctx, store.Approval{
		ID:           id,
		RunID:        run.id,
		PermissionID: perm.ID,
		Tool:         perm.Tool,
		ArgsDigest:   digest(perm.Summary),
		Status:       "pending",
		CreatedAt:    time.Now(),
	}); err != nil {
		s.log.Warn("create approval failed", "run", run.id, "error", err)
	}

	ch, err := s.channel(chat.Platform)
	if err != nil {
		s.log.Warn("approval channel missing", "platform", chat.Platform)
		return
	}
	footer := ""
	if timeout := s.cfg.Workbench.ApprovalTimeout; timeout > 0 {
		footer = "请在 " + timeout.String() + " 内处理，超时将自动拒绝"
	}
	ref, err := ch.Send(ctx, chat, domain.Outbound{
		Title:    "🔐 需要审批",
		Tone:     domain.ToneWarning,
		Footer:   footer,
		Markdown: true,
		Approval: &prompt,
	})
	if err != nil {
		s.log.Warn("send approval failed", "run", run.id, "error", err)
		// If the user cannot see the prompt, reject rather than leave the
		// kernel blocked forever.
		resolveCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = s.agent.ResolvePermission(resolveCtx, perm, string(domain.DecisionReject))
		cancel()
		_ = s.store.ResolveApproval(context.Background(), id, "expired")
		return
	}

	pending := &pendingApproval{
		id:      id,
		run:     run,
		session: sess,
		perm:    perm,
		message: ref,
		hasMsg:  true,
		created: time.Now(),
	}
	s.approvalsMu.Lock()
	s.approvals[id] = pending
	s.approvalsMu.Unlock()

	go s.approvalTimeout(ctx, pending)
}

func (s *Service) approvalTimeout(ctx context.Context, p *pendingApproval) {
	timeout := s.cfg.Workbench.ApprovalTimeout
	if timeout <= 0 {
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-p.run.done:
		return
	case <-ctx.Done():
		return
	case <-timer.C:
		s.expireApproval(p)
	}
}

func (s *Service) handleApproval(ctx context.Context, in domain.Inbound) error {
	id := in.Approval.ApprovalID
	s.approvalsMu.Lock()
	p := s.approvals[id]
	s.approvalsMu.Unlock()
	if p == nil {
		s.send(ctx, in, "审批已过期或不存在。")
		return nil
	}

	p.session.mu.Lock()
	owner := p.session.row.UserID
	p.session.mu.Unlock()
	if in.UserID != owner {
		s.send(ctx, in, "只有发起任务的用户可以审批。")
		return nil
	}

	// Claim the approval only after the operator check. A stranger clicking a
	// forwarded card must not consume the owner's pending approval.
	s.approvalsMu.Lock()
	if s.approvals[id] != p || p.resolved {
		s.approvalsMu.Unlock()
		s.send(ctx, in, "审批已处理或已过期。")
		return nil
	}
	p.resolved = true
	delete(s.approvals, id)
	s.approvalsMu.Unlock()

	decision := in.Approval.Decision
	err := s.agent.ResolvePermission(ctx, p.perm, string(decision))
	if err != nil {
		if agent.IsNotFound(err) {
			_ = s.store.ResolveApproval(context.Background(), p.id, "expired")
			s.update(ctx, p.message, domain.Outbound{
				Title:         "⌛ 审批已过期",
				Tone:          domain.ToneWarning,
				Text:          "内核中已不存在该审批请求，可能已超时或被其他操作处理。",
				Final:         true,
				ClearKeyboard: true,
			})
			return nil
		}
		s.log.Warn("resolve permission failed", "approval", p.id, "error", err)
		s.approvalsMu.Lock()
		p.resolved = false
		s.approvals[p.id] = p
		s.approvalsMu.Unlock()
		s.send(ctx, in, "审批提交失败: "+err.Error())
		return nil
	}

	status := "approved"
	title := "✅ 已允许"
	tone := domain.ToneSuccess
	if decision == domain.DecisionReject {
		status = "rejected"
		title = "🚫 已拒绝"
		tone = domain.ToneWarning
	}
	_ = s.store.ResolveApproval(context.Background(), p.id, status)

	p.session.mu.Lock()
	if p.run != nil {
		markWaitingTool(p.run, p.perm.CallID, status, "")
	}
	p.session.mu.Unlock()

	text := "**" + render.ToolLabel(p.perm.Tool) + "**"
	if summary := render.ToolSummary(p.perm.Tool, p.perm.Summary); summary != "" {
		text += "\n`" + summary + "`"
	}
	s.update(ctx, p.message, domain.Outbound{
		Title:         title,
		Tone:          tone,
		Text:          text,
		Final:         true,
		ClearKeyboard: true,
	})
	s.log.Info("approval resolved", "approval", p.id, "decision", decision)
	return nil
}

func (s *Service) expireApproval(p *pendingApproval) {
	s.approvalsMu.Lock()
	if p.resolved {
		s.approvalsMu.Unlock()
		return
	}
	p.resolved = true
	delete(s.approvals, p.id)
	s.approvalsMu.Unlock()

	resolveCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	_ = s.agent.ResolvePermission(resolveCtx, p.perm, string(domain.DecisionReject))
	cancel()
	_ = s.store.ResolveApproval(context.Background(), p.id, "expired")

	p.session.mu.Lock()
	if p.run != nil {
		markWaitingTool(p.run, p.perm.CallID, "denied", "审批超时")
	}
	p.session.mu.Unlock()

	if p.hasMsg {
		updateCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		s.update(updateCtx, p.message, domain.Outbound{
			Title:         "⌛ 审批已超时",
			Tone:          domain.ToneWarning,
			Text:          "未在规定时间内处理，已自动拒绝。",
			Final:         true,
			ClearKeyboard: true,
		})
		cancel()
	}
}

// existingToolLine returns the tool row for callID when the kernel already
// reported the tool call before asking for permission (Claude Code emits the
// assistant tool_use block before its can_use_tool control request).
func existingToolLine(run *runState, callID string) *toolLine {
	if strings.TrimSpace(callID) == "" {
		return nil
	}
	return findTool(run, callID)
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func markWaitingTool(run *runState, callID, status, errText string) {
	switch status {
	case "approved":
		status = "done"
	case "rejected":
		status = "denied"
	}
	for i := len(run.tools) - 1; i >= 0; i-- {
		line := run.tools[i]
		if line.Status != "waiting" {
			continue
		}
		if callID != "" && line.CallID != "" && line.CallID != callID {
			continue
		}
		line.Status = status
		line.Error = errText
		run.dirty = true
		return
	}
}

func (s *Service) cleanupApprovals(run *runState) {
	s.approvalsMu.Lock()
	var stale []*pendingApproval
	for id, p := range s.approvals {
		if p.run == run {
			p.resolved = true
			delete(s.approvals, id)
			stale = append(stale, p)
		}
	}
	s.approvalsMu.Unlock()

	for _, p := range stale {
		_ = s.store.ResolveApproval(context.Background(), p.id, "expired")
		if p.hasMsg {
			updateCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			s.update(updateCtx, p.message, domain.Outbound{
				Title:         "⏹ 审批已失效",
				Tone:          domain.ToneMuted,
				Text:          "任务已结束，未处理的审批已失效。",
				Final:         true,
				ClearKeyboard: true,
			})
			cancel()
		}
	}
}
