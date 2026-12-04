package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/agent/opencode"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

const (
	maxFormFields       = 10
	maxFormOptions      = 12
	maxFormTotalOptions = 60
)

// formSupported keeps the first version deliberately narrow: only option
// fields can be rendered as buttons. Anything else is cancelled instead of
// showing a prompt the user cannot answer.
func formSupported(form agent.Form) bool {
	if len(form.Fields) == 0 || len(form.Fields) > maxFormFields {
		return false
	}
	seenKeys := make(map[string]bool, len(form.Fields))
	totalOptions := 0
	for _, field := range form.Fields {
		if field.Key == "" || seenKeys[field.Key] {
			return false
		}
		seenKeys[field.Key] = true
		// The question tool marks option fields custom=true so clients may
		// offer a free-text answer in addition to the suggestions. We still
		// render the options as buttons; the custom path is not exposed yet.
		if field.Type != "string" || field.Conditional || field.Hidden {
			return false
		}
		if len(field.Options) == 0 || len(field.Options) > maxFormOptions {
			return false
		}
		totalOptions += len(field.Options)
		if totalOptions > maxFormTotalOptions {
			return false
		}
		for _, option := range field.Options {
			if strings.TrimSpace(option.Value) == "" {
				return false
			}
		}
	}
	return true
}

func (s *Service) requestForm(ctx context.Context, sess *sessionState, run *runState, form agent.Form) {
	if !formSupported(form) {
		s.cancelUnsupportedForm(ctx, sess, run, form)
		return
	}
	id := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	pending := &pendingForm{
		id:      id,
		run:     run,
		session: sess,
		form:    form,
		answers: make(map[string]int, len(form.Fields)),
		created: time.Now(),
	}

	sess.mu.Lock()
	if sess.run != run || run.final {
		sess.mu.Unlock()
		return
	}
	run.tools = append(run.tools, &toolLine{
		CallID: "form:" + id,
		Tool:   "question",
		Input:  truncate(formToolInput(form), 500),
		Status: "waiting",
	})
	run.dirty = true
	chat := domain.ChatRef{Platform: domain.Platform(sess.row.Platform), ChatID: sess.row.ChatID, ThreadID: sess.row.ThreadID}
	sess.mu.Unlock()

	// Register before sending so a run that finishes while the channel is
	// sending can still invalidate the form and update its message.
	s.formsMu.Lock()
	s.forms[id] = pending
	s.formsMu.Unlock()

	ch, err := s.channel(chat.Platform)
	if err != nil {
		s.log.Warn("form channel missing", "platform", chat.Platform)
		s.dropForm(pending)
		s.markFormTool(pending, "denied", "无法显示表单")
		s.cancelFormPrompt(pending, "无法显示表单")
		return
	}
	ref, err := ch.Send(ctx, chat, s.formPendingOutbound(pending))
	if err != nil {
		s.log.Warn("send form failed", "run", run.id, "form", id, "error", err)
		// Do not leave the kernel blocked on a form the user never saw.
		s.dropForm(pending)
		s.markFormTool(pending, "denied", "无法显示表单")
		s.cancelFormPrompt(pending, "无法显示表单")
		s.sendFormNotice(ctx, chat, "无法显示交互表单，已自动取消本次请求。")
		return
	}

	s.formsMu.Lock()
	active := !pending.resolved && s.forms[id] == pending
	if active {
		pending.message = ref
		pending.hasMsg = true
	}
	s.formsMu.Unlock()
	if !active {
		// The run ended while the message was being sent.
		s.cancelFormPrompt(pending, "任务已结束")
		updateCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		s.update(updateCtx, ref, resolvedFormOutbound(pending, "⏹ 表单已失效", domain.ToneMuted, "任务已结束，未处理的表单已失效。"))
		cancel()
		return
	}

	go s.formTimeout(ctx, pending)
}

func (s *Service) formMessage(p *pendingForm) (domain.MessageRef, bool) {
	s.formsMu.Lock()
	defer s.formsMu.Unlock()
	return p.message, p.hasMsg
}

func (s *Service) dropForm(p *pendingForm) {
	s.formsMu.Lock()
	if s.forms[p.id] == p {
		p.resolved = true
		delete(s.forms, p.id)
	}
	s.formsMu.Unlock()
}

func (s *Service) formTimeout(ctx context.Context, p *pendingForm) {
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
		s.expireForm(p)
	}
}

func (s *Service) expireForm(p *pendingForm) {
	s.formsMu.Lock()
	if p.resolved || s.forms[p.id] != p {
		s.formsMu.Unlock()
		return
	}
	p.resolved = true
	delete(s.forms, p.id)
	s.formsMu.Unlock()

	cancelCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	_ = s.agent.CancelForm(cancelCtx, p.session.kernelSessionID(), p.form.ID)
	cancel()

	s.markFormTool(p, "denied", "表单超时")
	if p.hasMsg {
		updateCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		s.update(updateCtx, p.message, resolvedFormOutbound(p, "⌛ 表单已超时", domain.ToneWarning, "未在规定时间内处理，已自动取消。"))
		cancel()
	}
	s.log.Info("form expired", "form", p.id, "run", p.run.id)
}

func (s *Service) handleFormChoice(ctx context.Context, in domain.Inbound) error {
	choice := in.Form
	s.formsMu.Lock()
	p := s.forms[choice.FormID]
	s.formsMu.Unlock()
	if p == nil {
		s.send(ctx, in, "表单已处理或已过期。")
		return nil
	}

	p.session.mu.Lock()
	owner := p.session.row.UserID
	p.session.mu.Unlock()
	if in.UserID != owner {
		s.send(ctx, in, "只有发起任务的用户可以操作表单。")
		return nil
	}

	switch choice.Action {
	case domain.FormCancel:
		return s.cancelFormChoice(ctx, in, p)
	case domain.FormSubmit:
		return s.submitFormChoice(ctx, in, p, -1, -1)
	case domain.FormChoose:
		if choice.FieldIndex < 0 || choice.FieldIndex >= len(p.form.Fields) {
			s.send(ctx, in, "无效的表单选项。")
			return nil
		}
		field := p.form.Fields[choice.FieldIndex]
		if choice.OptionIndex < 0 || choice.OptionIndex >= len(field.Options) {
			s.send(ctx, in, "无效的表单选项。")
			return nil
		}
		if len(p.form.Fields) == 1 {
			return s.submitFormChoice(ctx, in, p, choice.FieldIndex, choice.OptionIndex)
		}
		out, ok := s.applyFormChoice(p, choice.FieldIndex, choice.OptionIndex)
		if !ok {
			s.send(ctx, in, "表单已处理或已过期。")
			return nil
		}
		if ref, hasMsg := s.formMessage(p); hasMsg {
			s.update(ctx, ref, out)
		}
		return nil
	default:
		s.send(ctx, in, "无效的表单操作。")
		return nil
	}
}

// applyFormChoice records a partial selection and returns the re-rendered
// prompt. The caller edits the existing message in place.
func (s *Service) applyFormChoice(p *pendingForm, fieldIndex, optionIndex int) (domain.Outbound, bool) {
	s.formsMu.Lock()
	defer s.formsMu.Unlock()
	if p.resolved || s.forms[p.id] != p {
		return domain.Outbound{}, false
	}
	p.answers[p.form.Fields[fieldIndex].Key] = optionIndex
	return s.formPendingOutbound(p), true
}

func (s *Service) submitFormChoice(ctx context.Context, in domain.Inbound, p *pendingForm, fieldIndex, optionIndex int) error {
	s.formsMu.Lock()
	if p.resolved || s.forms[p.id] != p {
		s.formsMu.Unlock()
		s.send(ctx, in, "表单已处理或已过期。")
		return nil
	}
	if fieldIndex >= 0 {
		p.answers[p.form.Fields[fieldIndex].Key] = optionIndex
	}
	if !formReady(p) {
		s.formsMu.Unlock()
		s.send(ctx, in, "请先为所有必填项选择一项。")
		return nil
	}
	p.resolved = true
	delete(s.forms, p.id)
	answer := formAnswer(p)
	s.formsMu.Unlock()

	kernelID := p.session.kernelSessionID()
	err := s.agent.ReplyForm(ctx, kernelID, p.form.ID, answer)
	if err != nil {
		var unsupported bool
		switch {
		case opencode.IsNotFound(err):
			s.markFormTool(p, "denied", "表单已过期")
			s.updateResolvedForm(p, "⌛ 表单已过期", domain.ToneWarning, "内核中已不存在该表单，可能已超时或被其他操作处理。")
			return nil
		case errors.Is(err, agent.ErrFormUnsupported):
			unsupported = true
			s.cancelFormPrompt(p, "当前内核不支持表单应答")
		default:
			s.formsMu.Lock()
			if s.forms[p.id] == nil {
				p.resolved = false
				s.forms[p.id] = p
			}
			s.formsMu.Unlock()
			s.send(ctx, in, "表单提交失败: "+err.Error())
			return nil
		}
		s.markFormTool(p, "denied", "表单提交失败")
		text := "表单提交失败，已自动取消。"
		if unsupported {
			text = "当前内核不支持表单应答，已自动取消。"
		}
		s.updateResolvedForm(p, "⌛ 表单已失效", domain.ToneWarning, text)
		return nil
	}

	preview := formResolvedText(p)
	s.markFormTool(p, "done", "")
	s.updateResolvedForm(p, "✅ 已提交", domain.ToneSuccess, preview)
	s.log.Info("form resolved", "form", p.id, "run", p.run.id, "fields", len(answer))
	return nil
}

func (s *Service) cancelFormChoice(ctx context.Context, in domain.Inbound, p *pendingForm) error {
	s.formsMu.Lock()
	if p.resolved || s.forms[p.id] != p {
		s.formsMu.Unlock()
		s.send(ctx, in, "表单已处理或已过期。")
		return nil
	}
	p.resolved = true
	delete(s.forms, p.id)
	s.formsMu.Unlock()

	s.cancelFormPrompt(p, "用户取消了表单")
	s.markFormTool(p, "denied", "已取消")
	s.updateResolvedForm(p, "🚫 已取消", domain.ToneWarning, "表单已取消，本轮继续执行。")
	s.log.Info("form cancelled", "form", p.id, "run", p.run.id)
	return nil
}

func (s *Service) cancelFormPrompt(p *pendingForm, reason string) {
	cancelCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.agent.CancelForm(cancelCtx, p.session.kernelSessionID(), p.form.ID); err != nil {
		s.log.Warn("cancel form failed", "form", p.id, "error", err, "reason", reason)
	}
}

func (s *Service) cancelUnsupportedForm(ctx context.Context, sess *sessionState, run *runState, form agent.Form) {
	sess.mu.Lock()
	if sess.run != run || run.final {
		sess.mu.Unlock()
		return
	}
	callID := "form:" + firstNonEmpty(form.ID, "unknown")
	run.tools = append(run.tools, &toolLine{
		CallID: callID,
		Tool:   "question",
		Input:  truncate(formToolInput(form), 500),
		Status: "waiting",
	})
	run.dirty = true
	chat := domain.ChatRef{Platform: domain.Platform(sess.row.Platform), ChatID: sess.row.ChatID, ThreadID: sess.row.ThreadID}
	sess.mu.Unlock()

	cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	_ = s.agent.CancelForm(cancelCtx, sess.kernelSessionID(), form.ID)
	cancel()

	sess.mu.Lock()
	markWaitingTool(run, callID, "denied", "当前版本不支持该表单")
	sess.mu.Unlock()

	s.sendFormNotice(ctx, chat, "该表单包含暂不支持的字段类型，已自动取消。请把需求写得更具体后重新发送。\n\n"+formNoticeText(form))
}

func (s *Service) cleanupForms(run *runState) {
	s.formsMu.Lock()
	var stale []*pendingForm
	for id, p := range s.forms {
		if p.run == run {
			p.resolved = true
			delete(s.forms, id)
			stale = append(stale, p)
		}
	}
	s.formsMu.Unlock()

	for _, p := range stale {
		s.markFormTool(p, "denied", "任务已结束")
		if p.hasMsg {
			updateCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			s.update(updateCtx, p.message, resolvedFormOutbound(p, "⏹ 表单已失效", domain.ToneMuted, "任务已结束，未处理的表单已失效。"))
			cancel()
		}
		s.log.Info("form invalidated", "form", p.id, "run", run.id)
	}
}

func (s *Service) updateResolvedForm(p *pendingForm, title string, tone domain.Tone, text string) {
	if !p.hasMsg {
		return
	}
	updateCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.update(updateCtx, p.message, resolvedFormOutbound(p, title, tone, text))
}

func (s *Service) markFormTool(p *pendingForm, status, errText string) {
	p.session.mu.Lock()
	defer p.session.mu.Unlock()
	if p.run != nil {
		markWaitingTool(p.run, "form:"+p.id, status, errText)
	}
}

func (s *Service) sendFormNotice(ctx context.Context, chat domain.ChatRef, text string) {
	ch, err := s.channel(chat.Platform)
	if err != nil {
		return
	}
	_, err = ch.Send(ctx, chat, domain.Outbound{
		Title:    "❓ 交互表单",
		Tone:     domain.ToneWarning,
		Text:     text,
		Markdown: true,
	})
	if err != nil {
		s.log.Warn("send form notice failed", "platform", chat.Platform, "error", err)
	}
}

func (s *Service) formPendingOutbound(p *pendingForm) domain.Outbound {
	return domain.Outbound{
		Title:    "❓ " + firstNonEmpty(p.form.Title, "需要确认"),
		Tone:     domain.ToneWarning,
		Text:     formBody(p),
		Footer:   formFooter(p, s.cfg.Workbench.ApprovalTimeout),
		Markdown: true,
		Form:     formPrompt(p),
	}
}

func resolvedFormOutbound(_ *pendingForm, title string, tone domain.Tone, text string) domain.Outbound {
	return domain.Outbound{
		Title:         title,
		Tone:          tone,
		Text:          text,
		Final:         true,
		ClearKeyboard: true,
	}
}

func formPrompt(p *pendingForm) *domain.FormPrompt {
	prompt := &domain.FormPrompt{
		ID:            p.id,
		SubmitAllowed: len(p.form.Fields) > 1 && formReady(p),
	}
	for _, field := range p.form.Fields {
		view := domain.FormFieldView{
			Title:       formFieldTitle(field),
			Description: field.Description,
			Required:    field.Required,
		}
		selected, hasAnswer := p.answers[field.Key]
		for i, option := range field.Options {
			view.Options = append(view.Options, domain.FormOptionView{
				Label:    option.Label,
				Selected: hasAnswer && selected == i,
			})
		}
		prompt.Fields = append(prompt.Fields, view)
	}
	return prompt
}

func formBody(p *pendingForm) string {
	var b strings.Builder
	for i, field := range p.form.Fields {
		if i > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("**")
		b.WriteString(formFieldTitle(field))
		b.WriteString("**")
		if field.Description != "" {
			b.WriteString("\n")
			b.WriteString(field.Description)
		}
		if index, ok := p.answers[field.Key]; ok && index >= 0 && index < len(field.Options) {
			b.WriteString("\n已选择：")
			b.WriteString(field.Options[index].Label)
		} else {
			b.WriteString("\n未选择")
		}
	}
	return b.String()
}

func formResolvedText(p *pendingForm) string {
	var b strings.Builder
	b.WriteString("**")
	b.WriteString(firstNonEmpty(p.form.Title, "表单"))
	b.WriteString("**")
	for _, field := range p.form.Fields {
		index, ok := p.answers[field.Key]
		if !ok || index < 0 || index >= len(field.Options) {
			continue
		}
		label := field.Options[index].Label
		switch {
		case len(p.form.Fields) == 1:
			b.WriteString("\n已选择：")
			b.WriteString(label)
		case field.Title != "":
			b.WriteString("\n- ")
			b.WriteString(field.Title)
			b.WriteString("：")
			b.WriteString(label)
		default:
			b.WriteString("\n- ")
			b.WriteString(label)
		}
	}
	return b.String()
}

func formFieldTitle(field agent.FormField) string {
	if title := strings.TrimSpace(field.Title); title != "" {
		return title
	}
	return "请选择"
}

func formFooter(p *pendingForm, timeout time.Duration) string {
	limit := ""
	if timeout > 0 {
		limit = "请在 " + timeout.String() + " 内处理，超时将自动取消"
	}
	if len(p.form.Fields) == 1 {
		if limit == "" {
			return "请选择一个选项"
		}
		return "请选择一个选项；" + limit
	}
	if !formReady(p) {
		if limit == "" {
			return "请为所有必填项选择一项"
		}
		return "请为所有必填项选择一项；" + limit
	}
	if limit == "" {
		return "确认无误后提交"
	}
	return "确认无误后提交；" + limit
}

func formReady(p *pendingForm) bool {
	for _, field := range p.form.Fields {
		if !field.Required {
			continue
		}
		if _, ok := p.answers[field.Key]; !ok {
			return false
		}
	}
	return true
}

func formAnswer(p *pendingForm) map[string]any {
	answer := make(map[string]any, len(p.answers))
	for _, field := range p.form.Fields {
		index, ok := p.answers[field.Key]
		if !ok || index < 0 || index >= len(field.Options) {
			continue
		}
		answer[field.Key] = field.Options[index].Value
	}
	return answer
}

func formToolInput(form agent.Form) string {
	var parts []string
	for _, field := range form.Fields {
		parts = append(parts, firstNonEmpty(field.Title, field.Key))
	}
	return firstNonEmpty(form.Title, "表单") + " · " + strings.Join(parts, "、")
}

func formNoticeText(form agent.Form) string {
	var b strings.Builder
	if form.Title != "" {
		b.WriteString("**")
		b.WriteString(form.Title)
		b.WriteString("**")
	}
	for _, field := range form.Fields {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString("- ")
		b.WriteString(firstNonEmpty(field.Title, field.Key))
		b.WriteString("（")
		b.WriteString(firstNonEmpty(field.Type, "unknown"))
		b.WriteString("）")
		if field.Description != "" {
			b.WriteString("：")
			b.WriteString(field.Description)
		}
	}
	return b.String()
}

func (s *sessionState) kernelSessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.row.KernelSessionID
}
