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
)

const (
	maxFormFields       = 10
	maxFormOptions      = 12
	maxFormTotalOptions = 60
)

// formSupported keeps the first version deliberately narrow: only fields that
// can be answered with buttons are rendered. String, multiselect and boolean
// fields qualify; anything else is cancelled instead of showing a prompt the
// user cannot answer.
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
		if field.Conditional || field.Hidden {
			return false
		}
		switch field.Type {
		case "string", "boolean":
		case "multiselect":
			if field.MinItems < 0 || field.MaxItems < 0 {
				return false
			}
			if field.MaxItems > 0 && field.MaxItems < field.MinItems {
				return false
			}
			// Without the custom free-text path every selection must come from
			// the rendered options, so an unsatisfiable minimum is unsupported.
			if field.MinItems > len(field.Options) {
				return false
			}
		default:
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
		id:       id,
		run:      run,
		session:  sess,
		platform: domain.Platform(sess.row.Platform),
		form:     form,
		answers:  make(map[string]map[int]bool, len(form.Fields)),
		created:  time.Now(),
	}

	sess.mu.Lock()
	if sess.run != run || run.final {
		sess.mu.Unlock()
		return
	}
	waitingFormToolLine(run, form, id)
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

func (s *Service) formStep(p *pendingForm) int {
	s.formsMu.Lock()
	defer s.formsMu.Unlock()
	return p.step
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
	if choice.Action == domain.FormChoose && s.sequentialForm(p) && choice.FieldIndex != s.formStep(p) {
		s.send(ctx, in, "本题已翻页，请使用当前问题下的按钮。")
		return nil
	}

	switch choice.Action {
	case domain.FormCancel:
		return s.cancelFormChoice(ctx, in, p)
	case domain.FormSubmit:
		if s.sequentialForm(p) {
			return s.advanceFormStep(ctx, in, p)
		}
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
		if len(p.form.Fields) == 1 && !fieldMultiple(field) {
			return s.submitFormChoice(ctx, in, p, choice.FieldIndex, choice.OptionIndex)
		}
		out, problem := s.applyFormChoice(p, choice.FieldIndex, choice.OptionIndex)
		if problem != "" {
			s.send(ctx, in, problem)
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

// applyFormChoice records a selection and returns the re-rendered prompt. A
// multiselect field toggles its option; other fields replace the selection.
// The caller edits the existing message in place.
func (s *Service) applyFormChoice(p *pendingForm, fieldIndex, optionIndex int) (domain.Outbound, string) {
	s.formsMu.Lock()
	defer s.formsMu.Unlock()
	if p.resolved || s.forms[p.id] != p {
		return domain.Outbound{}, "表单已处理或已过期。"
	}
	field := p.form.Fields[fieldIndex]
	if fieldMultiple(field) {
		selected := p.answers[field.Key]
		if selected == nil {
			selected = make(map[int]bool, len(field.Options))
			p.answers[field.Key] = selected
		}
		if selected[optionIndex] {
			delete(selected, optionIndex)
			if len(selected) == 0 {
				delete(p.answers, field.Key)
			}
		} else {
			if field.MaxItems > 0 && len(selected) >= field.MaxItems {
				return domain.Outbound{}, fmt.Sprintf("该问题最多选择 %d 项。", field.MaxItems)
			}
			selected[optionIndex] = true
		}
	} else {
		p.answers[field.Key] = map[int]bool{optionIndex: true}
	}
	return s.formPendingOutbound(p), ""
}

// sequentialForm asks Telegram users one field at a time. A single inline
// keyboard can show only one group of options cleanly, so multi-field forms
// become a short sequence instead of one crowded keyboard.
func (s *Service) sequentialForm(p *pendingForm) bool {
	return p.platform == domain.PlatformTelegram && len(p.form.Fields) > 1
}

// advanceFormStep records the current field and edits the message to show the
// next one. The last step submits the whole form.
func (s *Service) advanceFormStep(ctx context.Context, in domain.Inbound, p *pendingForm) error {
	s.formsMu.Lock()
	if p.resolved || s.forms[p.id] != p {
		s.formsMu.Unlock()
		s.send(ctx, in, "表单已处理或已过期。")
		return nil
	}
	if p.step >= len(p.form.Fields)-1 {
		s.formsMu.Unlock()
		return s.submitFormChoice(ctx, in, p, -1, -1)
	}
	field := p.form.Fields[p.step]
	if field.Required && !fieldReady(p, field) {
		s.formsMu.Unlock()
		s.send(ctx, in, "请先完成本题。")
		return nil
	}
	p.step++
	out := s.formPendingOutbound(p)
	s.formsMu.Unlock()

	if ref, hasMsg := s.formMessage(p); hasMsg {
		s.update(ctx, ref, out)
	}
	return nil
}

func (s *Service) submitFormChoice(ctx context.Context, in domain.Inbound, p *pendingForm, fieldIndex, optionIndex int) error {
	s.formsMu.Lock()
	if p.resolved || s.forms[p.id] != p {
		s.formsMu.Unlock()
		s.send(ctx, in, "表单已处理或已过期。")
		return nil
	}
	if fieldIndex >= 0 {
		field := p.form.Fields[fieldIndex]
		if fieldMultiple(field) {
			if p.answers[field.Key] == nil {
				p.answers[field.Key] = make(map[int]bool, len(field.Options))
			}
			p.answers[field.Key][optionIndex] = true
		} else {
			p.answers[field.Key] = map[int]bool{optionIndex: true}
		}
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
		case agent.IsNotFound(err):
			s.markFormTool(p, "denied", "表单已过期")
			s.updateResolvedForm(ctx, p, "⌛ 表单已过期", domain.ToneWarning, "内核中已不存在该表单，可能已超时或被其他操作处理。")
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
		s.updateResolvedForm(ctx, p, "⌛ 表单已失效", domain.ToneWarning, text)
		return nil
	}

	preview := formResolvedText(p)
	s.markFormTool(p, "done", "")
	s.updateResolvedForm(ctx, p, "✅ 已提交", domain.ToneSuccess, preview)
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
	s.updateResolvedForm(ctx, p, "🚫 已取消", domain.ToneWarning, "表单已取消，本轮继续执行。")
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
	callID := waitingFormToolLine(run, form, firstNonEmpty(form.ID, "unknown"))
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

// updateResolvedForm edits the form message in place. The caller's context is
// kept (minus cancellation) so the Feishu channel can return the new card in
// the in-flight card callback response instead of racing it with a PATCH.
func (s *Service) updateResolvedForm(ctx context.Context, p *pendingForm, title string, tone domain.Tone, text string) {
	if !p.hasMsg {
		return
	}
	updateCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	s.update(updateCtx, p.message, resolvedFormOutbound(p, title, tone, text))
}

func (s *Service) markFormTool(p *pendingForm, status, errText string) {
	p.session.mu.Lock()
	defer p.session.mu.Unlock()
	if p.run != nil {
		markWaitingTool(p.run, pendingFormCallID(p.form, p.id), status, errText)
	}
}

// pendingFormCallID is the tool-row key the form owns. Kernels that attach a
// form to a tool call (Claude Code AskUserQuestion) reuse that call's row;
// others get a synthetic form row.
func pendingFormCallID(form agent.Form, localID string) string {
	if strings.TrimSpace(form.CallID) != "" {
		return form.CallID
	}
	return "form:" + localID
}

// waitingFormToolLine marks the form's tool row as waiting, updating the
// existing row for a kernel tool call instead of adding a duplicate. Caller
// holds sess.mu.
func waitingFormToolLine(run *runState, form agent.Form, localID string) string {
	callID := pendingFormCallID(form, localID)
	input := truncate(formToolInput(form), 500)
	if strings.TrimSpace(form.CallID) != "" {
		if line := findTool(run, form.CallID); line != nil {
			line.Tool = "question"
			line.Input = input
			line.Status = "waiting"
			line.Error = ""
			line.Output = ""
			return callID
		}
	}
	run.tools = append(run.tools, &toolLine{
		CallID: callID,
		Tool:   "question",
		Input:  input,
		Status: "waiting",
	})
	return callID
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
		Text:     s.formBody(p),
		Footer:   s.formFooter(p, s.cfg.Workbench.ApprovalTimeout),
		Markdown: true,
		Form:     s.formPrompt(p),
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

func (s *Service) formPrompt(p *pendingForm) *domain.FormPrompt {
	if s.sequentialForm(p) {
		field := p.form.Fields[p.step]
		last := p.step == len(p.form.Fields)-1
		ready := fieldReady(p, field)
		prompt := &domain.FormPrompt{
			ID:          p.id,
			Fields:      []domain.FormFieldView{formFieldView(p, p.step, field)},
			SubmitLabel: "下一题",
		}
		if last {
			prompt.SubmitLabel = "提交"
			prompt.SubmitAllowed = formReady(p)
		} else {
			// An optional field can be skipped; a required one needs an answer.
			prompt.SubmitAllowed = ready || !field.Required
		}
		return prompt
	}

	prompt := &domain.FormPrompt{
		ID:            p.id,
		SubmitAllowed: !formAutoSubmits(p) && formReady(p),
		SubmitLabel:   "提交",
	}
	for i, field := range p.form.Fields {
		prompt.Fields = append(prompt.Fields, formFieldView(p, i, field))
	}
	return prompt
}

func formFieldView(p *pendingForm, index int, field agent.FormField) domain.FormFieldView {
	view := domain.FormFieldView{
		Index:       index,
		Title:       formFieldTitle(field),
		Description: field.Description,
		Required:    field.Required,
		Multiple:    fieldMultiple(field),
	}
	selected := p.answers[field.Key]
	for i, option := range field.Options {
		view.Options = append(view.Options, domain.FormOptionView{
			Label:    option.Label,
			Selected: selected[i],
		})
	}
	return view
}

// formAutoSubmits reports whether clicking one option settles the whole form.
// Multiselect needs a separate submit even when it is the only field.
func formAutoSubmits(p *pendingForm) bool {
	return len(p.form.Fields) == 1 && !fieldMultiple(p.form.Fields[0])
}

func (s *Service) formBody(p *pendingForm) string {
	fields := p.form.Fields
	if s.sequentialForm(p) {
		fields = fields[p.step : p.step+1]
	}
	var b strings.Builder
	for i, field := range fields {
		if i > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("**")
		b.WriteString(formFieldTitle(field))
		b.WriteString("**")
		if fieldMultiple(field) {
			b.WriteString("（可多选）")
		}
		if field.Description != "" {
			b.WriteString("\n")
			b.WriteString(field.Description)
		}
		if labels := selectedLabels(field, p.answers[field.Key]); len(labels) > 0 {
			b.WriteString("\n已选择：")
			b.WriteString(strings.Join(labels, "、"))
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
		labels := selectedLabels(field, p.answers[field.Key])
		if len(labels) == 0 {
			continue
		}
		value := strings.Join(labels, "、")
		switch {
		case len(p.form.Fields) == 1:
			b.WriteString("\n已选择：")
			b.WriteString(value)
		case field.Title != "":
			b.WriteString("\n- ")
			b.WriteString(field.Title)
			b.WriteString("：")
			b.WriteString(value)
		default:
			b.WriteString("\n- ")
			b.WriteString(value)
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

func (s *Service) formFooter(p *pendingForm, timeout time.Duration) string {
	limit := ""
	if timeout > 0 {
		limit = "请在 " + timeout.String() + " 内处理，超时将自动取消"
	}
	hint := ""
	if s.sequentialForm(p) {
		field := p.form.Fields[p.step]
		last := p.step == len(p.form.Fields)-1
		switch {
		case last && !formReady(p):
			hint = "请完成本题后提交"
		case last:
			hint = "确认无误后提交"
		case !fieldReady(p, field):
			hint = "请完成本题后继续"
		case fieldMultiple(field):
			hint = "可多选，选好后点下一题"
		default:
			hint = "选好后点下一题"
		}
		hint = fmt.Sprintf("第 %d/%d 题；%s", p.step+1, len(p.form.Fields), hint)
	} else {
		switch {
		case len(p.form.Fields) == 1 && !fieldMultiple(p.form.Fields[0]):
			hint = "请选择一个选项"
		case !formReady(p):
			hint = "请完成所有必填项"
		case len(p.form.Fields) == 1:
			hint = "可多选，确认后提交"
		default:
			hint = "确认无误后提交"
		}
	}
	if limit == "" {
		return hint
	}
	return hint + "；" + limit
}

func formReady(p *pendingForm) bool {
	for _, field := range p.form.Fields {
		if !fieldReady(p, field) {
			return false
		}
	}
	return true
}

func fieldReady(p *pendingForm, field agent.FormField) bool {
	selected := p.answers[field.Key]
	need := field.MinItems
	if field.Required && need < 1 {
		need = 1
	}
	if len(selected) < need {
		return false
	}
	if field.MaxItems > 0 && len(selected) > field.MaxItems {
		return false
	}
	return true
}

func formAnswer(p *pendingForm) map[string]any {
	answer := make(map[string]any, len(p.answers))
	for _, field := range p.form.Fields {
		selected := p.answers[field.Key]
		if len(selected) == 0 {
			continue
		}
		if fieldMultiple(field) {
			values := make([]string, 0, len(selected))
			for i, option := range field.Options {
				if selected[i] {
					values = append(values, option.Value)
				}
			}
			if len(values) > 0 {
				answer[field.Key] = values
			}
			continue
		}
		for i, option := range field.Options {
			if !selected[i] {
				continue
			}
			if field.Type == "boolean" {
				answer[field.Key] = option.Value == "true"
			} else {
				answer[field.Key] = option.Value
			}
			break
		}
	}
	return answer
}

func fieldMultiple(field agent.FormField) bool {
	return field.Type == "multiselect"
}

// selectedLabels lists the chosen option labels in option order.
func selectedLabels(field agent.FormField, selected map[int]bool) []string {
	if len(selected) == 0 {
		return nil
	}
	labels := make([]string, 0, len(selected))
	for i, option := range field.Options {
		if selected[i] {
			labels = append(labels, option.Label)
		}
	}
	return labels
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
