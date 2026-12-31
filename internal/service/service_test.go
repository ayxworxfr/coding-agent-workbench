package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/config"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
	"github.com/ayxworxfr/coding-agent-workbench/internal/store"
)

type fakeAgent struct {
	mu              sync.Mutex
	name            string
	sessions        []string
	prompts         []string
	promptDirs      []string
	promptTaskIDs   []string
	aborts          []string
	steers          []string
	steerTaskIDs    []string
	steerErr        error
	steerFn         func(context.Context, agent.Session, string) error
	compacts        []string
	compactErr      error
	resolves        []resolveCall
	forms           []string
	replies         []formReply
	stream          chan agent.Event
	nextID          int
	healthErr       error
	pendingForms    []agent.Form
	msgs            []agent.Message
	providers       []agent.Provider
	providerBatches [][]agent.Provider
	providerCalls   int
	sessionUsage    agent.SessionUsage
	usageErr        error
	abortErr        error
	abortFn         func(context.Context, string) error
	promptErr       error
}

type formReply struct {
	SessionID string
	FormID    string
	Answer    map[string]any
}

type resolveCall struct {
	Permission agent.Permission
	Decision   string
}

func (f *fakeAgent) Name() string {
	if f.name != "" {
		return f.name
	}
	return "opencode"
}

func (f *fakeAgent) Health(context.Context) (string, error) { return "test", f.healthErr }

func (f *fakeAgent) CreateSession(_ context.Context, title, directory string) (agent.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.sessions = append(f.sessions, title+"|"+directory)
	return agent.Session{ID: fmt.Sprintf("ses_%d", f.nextID), Title: title, Directory: directory}, nil
}

func (f *fakeAgent) Prompt(_ context.Context, session agent.Session, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prompts = append(f.prompts, session.ID+": "+text)
	f.promptDirs = append(f.promptDirs, session.Directory)
	f.promptTaskIDs = append(f.promptTaskIDs, session.TaskID)
	return f.promptErr
}

func (f *fakeAgent) Abort(ctx context.Context, sessionID string) error {
	f.mu.Lock()
	fn := f.abortFn
	err := f.abortErr
	f.aborts = append(f.aborts, sessionID)
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, sessionID)
	}
	return err
}

func (f *fakeAgent) Compact(_ context.Context, sessionID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.compacts = append(f.compacts, sessionID)
	return f.compactErr
}

func (f *fakeAgent) ResolvePermission(_ context.Context, p agent.Permission, decision string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolves = append(f.resolves, resolveCall{Permission: p, Decision: decision})
	return nil
}

func (f *fakeAgent) ReplyForm(_ context.Context, sessionID, formID string, answer map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replies = append(f.replies, formReply{SessionID: sessionID, FormID: formID, Answer: answer})
	return nil
}

func (f *fakeAgent) CancelForm(_ context.Context, sessionID, formID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forms = append(f.forms, sessionID+":"+formID)
	return nil
}

func (f *fakeAgent) PendingForms(context.Context, string) ([]agent.Form, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]agent.Form(nil), f.pendingForms...), nil
}

func (f *fakeAgent) Messages(context.Context, string) ([]agent.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]agent.Message(nil), f.msgs...), nil
}

func (f *fakeAgent) SessionInfo(context.Context, string) (agent.SessionUsage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessionUsage, f.usageErr
}

func (f *fakeAgent) ListProviders(context.Context) ([]agent.Provider, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.providerBatches) > 0 {
		index := f.providerCalls
		if index >= len(f.providerBatches) {
			index = len(f.providerBatches) - 1
		}
		f.providerCalls++
		return append([]agent.Provider(nil), f.providerBatches[index]...), nil
	}
	return append([]agent.Provider(nil), f.providers...), nil
}

func (f *fakeAgent) Stream(context.Context) <-chan agent.Event { return f.stream }

type callbackMarkerKey struct{}

type fakeChannel struct {
	platform  domain.Platform
	mu        sync.Mutex
	sent      []domain.Outbound
	updated   []domain.Outbound
	markers   []bool
	updateErr error
	sendErr   error
	nextID    int
}

func (f *fakeChannel) Name() domain.Platform {
	if f.platform != "" {
		return f.platform
	}
	return domain.PlatformFeishu
}
func (f *fakeChannel) Run(ctx context.Context, _ domain.Handler) error {
	<-ctx.Done()
	return ctx.Err()
}
func (f *fakeChannel) Send(_ context.Context, chat domain.ChatRef, msg domain.Outbound) (domain.MessageRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		return domain.MessageRef{}, f.sendErr
	}
	f.nextID++
	f.sent = append(f.sent, msg)
	return domain.MessageRef{ChatRef: chat, MessageID: fmt.Sprintf("m%d", f.nextID)}, nil
}
func (f *fakeChannel) Update(ctx context.Context, _ domain.MessageRef, msg domain.Outbound) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, marked := ctx.Value(callbackMarkerKey{}).(bool)
	f.updated = append(f.updated, msg)
	f.markers = append(f.markers, marked)
	return f.updateErr
}

// markerFor reports whether the update with the given title retained a value
// from the inbound callback context.
func (f *fakeChannel) markerFor(title string) (bool, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.updated) - 1; i >= 0; i-- {
		if f.updated[i].Title == title {
			return f.markers[i], true
		}
	}
	return false, false
}
func (f *fakeChannel) lastUpdated() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.updated) == 0 {
		return ""
	}
	msg := f.updated[len(f.updated)-1]
	return strings.Join([]string{msg.Title, msg.Text, msg.Footer}, "\n")
}
func (f *fakeChannel) lastSent() domain.Outbound {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) == 0 {
		return domain.Outbound{}
	}
	return f.sent[len(f.sent)-1]
}
func (f *fakeChannel) lastUpdatedMsg() domain.Outbound {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.updated) == 0 {
		return domain.Outbound{}
	}
	return f.updated[len(f.updated)-1]
}

func newTestService(t *testing.T) (*Service, *fakeAgent, *fakeChannel, context.Context) {
	t.Helper()
	return newTestServiceForPlatform(t, domain.PlatformFeishu)
}

func newTestServiceForPlatform(t *testing.T, platform domain.Platform) (*Service, *fakeAgent, *fakeChannel, context.Context) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "wb.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	cfg := config.Config{
		Workbench: config.Workbench{
			Workdir:         t.TempDir(),
			StreamInterval:  200 * time.Millisecond,
			ApprovalTimeout: 2 * time.Second,
			RunTimeout:      0,
		},
		Feishu:   config.Feishu{AllowedOpenIDs: []string{"ou_1"}},
		Telegram: config.Telegram{AllowedUserIDs: []int64{123}},
	}
	fa := &fakeAgent{stream: make(chan agent.Event, 32)}
	fc := &fakeChannel{platform: platform}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := New(cfg, log, st, fa, fc)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = st.Close()
	})
	return svc, fa, fc, ctx
}

func telegramInbound(text string) domain.Inbound {
	return domain.Inbound{
		Kind:      domain.InboundMessage,
		Platform:  domain.PlatformTelegram,
		EventID:   fmt.Sprintf("tgevt-%d", time.Now().UnixNano()),
		UserID:    "123",
		ChatID:    "123",
		MessageID: "tmsg_1",
		Text:      text,
	}
}

func telegramFormAction(id string, field, option int, action domain.FormAction) domain.Inbound {
	return domain.Inbound{
		Kind:     domain.InboundForm,
		Platform: domain.PlatformTelegram,
		EventID:  fmt.Sprintf("tgform-%d-%d-%s-%d", field, option, action, time.Now().UnixNano()),
		UserID:   "123",
		ChatID:   "123",
		Form: &domain.FormChoice{
			FormID: id, FieldIndex: field, OptionIndex: option, Action: action,
		},
	}
}

func inbound(text string) domain.Inbound {
	return domain.Inbound{
		Kind:      domain.InboundMessage,
		Platform:  domain.PlatformFeishu,
		EventID:   fmt.Sprintf("evt-%d", time.Now().UnixNano()),
		UserID:    "ou_1",
		ChatID:    "chat_1",
		MessageID: "msg_1",
		Text:      text,
	}
}

func TestRunScheduledPromptBusyReturnsErrorWithoutChatNotice(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("占用会话")); err != nil {
		t.Fatal(err)
	}
	fc.mu.Lock()
	sentBefore := len(fc.sent)
	fc.mu.Unlock()

	err := svc.RunScheduledPrompt(ctx, "feishu", "ou_1", "chat_1", "", "定时任务")
	if !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("RunScheduledPrompt while busy = %v, want ErrSessionBusy", err)
	}
	fc.mu.Lock()
	if len(fc.sent) != sentBefore {
		fc.mu.Unlock()
		t.Fatalf("scheduled busy sent chat messages: %+v", fc.sent[sentBefore:])
	}
	fc.mu.Unlock()

	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventTextDelta, SessionID: "ses_1", Delta: "好"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})
	if err := svc.RunScheduledPrompt(ctx, "feishu", "ou_1", "chat_1", "", "定时任务"); err != nil {
		t.Fatalf("RunScheduledPrompt when idle: %v", err)
	}
	fa.mu.Lock()
	defer fa.mu.Unlock()
	for _, prompt := range fa.prompts {
		if strings.Contains(prompt, "定时任务") {
			return
		}
	}
	t.Fatalf("scheduled prompt did not reach agent: %v", fa.prompts)
}

func TestFinalUpdateFailureStillDeliversFinalState(t *testing.T) {
	svc, _, fc, ctx := newTestService(t)
	fc.mu.Lock()
	fc.updateErr = errors.New("message to edit was deleted")
	fc.mu.Unlock()

	if err := svc.Handle(ctx, inbound("hello")); err != nil {
		t.Fatal(err)
	}
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventTextDelta, SessionID: "ses_1", Delta: "最终结果"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})

	fc.mu.Lock()
	defer fc.mu.Unlock()
	if len(fc.sent) < 2 {
		t.Fatalf("final state was not sent as a new message: sent=%+v", fc.sent)
	}
	last := fc.sent[len(fc.sent)-1]
	if !last.Final || !strings.Contains(last.Text, "最终结果") {
		t.Fatalf("fallback final message = %+v", last)
	}
}

func TestScheduledPromptFailureSendsChatNotice(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	fa.mu.Lock()
	fa.promptErr = errors.New("kernel refused")
	fa.mu.Unlock()

	err := svc.RunScheduledPrompt(ctx, "feishu", "ou_1", "chat_1", "", "定时任务")
	if err == nil || !strings.Contains(err.Error(), "kernel refused") {
		t.Fatalf("RunScheduledPrompt err = %v", err)
	}
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if len(fc.sent) == 0 {
		t.Fatal("scheduled failure sent no chat notice")
	}
	last := fc.sent[len(fc.sent)-1]
	if !strings.Contains(last.Text, "定时任务失败") || !strings.Contains(last.Text, "kernel refused") {
		t.Fatalf("failure notice = %+v", last)
	}
}

func TestStopAbortFailureIsReportedAndRunStaysActive(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("hello")); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	fa.abortErr = errors.New("kernel abort timeout")
	fa.mu.Unlock()

	if err := svc.Handle(ctx, inbound("/stop")); err != nil {
		t.Fatal(err)
	}
	if got := fc.lastSent().Text; !strings.Contains(got, "未能确认") || !strings.Contains(got, "kernel abort timeout") {
		t.Fatalf("stop failure notice = %q", got)
	}
	sess := svc.sessions["feishu|ou_1|chat_1|"]
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.run == nil {
		t.Fatal("run was cleared although kernel abort was not confirmed")
	}
}

func TestStartAbortsStaleKernelSessions(t *testing.T) {
	svc, fa, _, ctx := newTestServiceForPlatform(t, domain.PlatformTelegram)
	sess, err := svc.store.GetOrCreateSession(ctx, "telegram", "123", "123", "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.store.SetSessionBackend(ctx, sess.ID, fa.Name()); err != nil {
		t.Fatal(err)
	}
	if err := svc.store.SetKernelSession(ctx, sess.ID, "ses_stale"); err != nil {
		t.Fatal(err)
	}
	if err := svc.store.CreateRun(ctx, store.Run{
		ID: "run-stale", SessionID: sess.ID, Status: "running", StartedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	defer fa.mu.Unlock()
	if len(fa.aborts) != 1 || fa.aborts[0] != "ses_stale" {
		t.Fatalf("aborts = %v", fa.aborts)
	}
}

func TestBackendSwitchResetsKernelSession(t *testing.T) {
	svc, fa, _, ctx := newTestService(t)
	fa.name = "claudecode"
	workdir := t.TempDir()
	sess, err := svc.store.GetOrCreateSession(ctx, "feishu", "ou_1", "chat_1", "", workdir)
	if err != nil {
		t.Fatal(err)
	}
	if sess.Backend != "claudecode" {
		t.Fatalf("new row backend = %q, want the schema default claudecode", sess.Backend)
	}
	if err := svc.store.SetSessionBackend(ctx, sess.ID, "opencode"); err != nil {
		t.Fatal(err)
	}
	if err := svc.store.SetKernelSession(ctx, sess.ID, "ses_old"); err != nil {
		t.Fatal(err)
	}

	if err := svc.Handle(ctx, inbound("hello")); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	prompts := append([]string(nil), fa.prompts...)
	sessions := append([]string(nil), fa.sessions...)
	dirs := append([]string(nil), fa.promptDirs...)
	fa.mu.Unlock()
	if len(sessions) != 1 {
		t.Fatalf("expected the kernel session to be recreated after a backend switch: %v", sessions)
	}
	if len(prompts) != 1 || !strings.HasPrefix(prompts[0], "ses_1: ") {
		t.Fatalf("prompts = %v; the old kernel session must not be reused", prompts)
	}
	if len(dirs) != 1 || dirs[0] != workdir {
		t.Fatalf("prompt dirs = %v, want %q", dirs, workdir)
	}

	rows, err := svc.store.ListSessions(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("sessions = %+v", rows)
	}
	if rows[0].Backend != "claudecode" || rows[0].KernelSessionID != "ses_1" || rows[0].Workdir != workdir {
		t.Fatalf("session row after switch = %+v", rows[0])
	}
}

func TestPromptClearsOrphanKernelForms(t *testing.T) {
	svc, fa, _, ctx := newTestService(t)
	fa.mu.Lock()
	fa.pendingForms = []agent.Form{{ID: "frm_orphan", Title: "Questions"}}
	fa.mu.Unlock()

	if err := svc.Handle(ctx, inbound("hello")); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	defer fa.mu.Unlock()
	if len(fa.aborts) != 1 || fa.aborts[0] != "ses_1" {
		t.Fatalf("aborts = %v", fa.aborts)
	}
	if len(fa.forms) != 1 || fa.forms[0] != "ses_1:frm_orphan" {
		t.Fatalf("cancelled forms = %v", fa.forms)
	}
	if len(fa.prompts) != 1 {
		t.Fatalf("prompt should still run: %v", fa.prompts)
	}
}

func TestPromptStreamsAndFinishes(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("hello")); err != nil {
		t.Fatalf("handle: %v", err)
	}
	fa.mu.Lock()
	if len(fa.prompts) != 1 || !strings.Contains(fa.prompts[0], "hello") {
		t.Fatalf("prompt = %+v", fa.prompts)
	}
	fa.mu.Unlock()

	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventTextDelta, SessionID: "ses_1", Delta: "world",
	})
	sess := svc.sessions["feishu|ou_1|chat_1|"]
	if sess == nil {
		t.Fatal("session state missing")
	}
	sess.mu.Lock()
	run := sess.run
	sess.mu.Unlock()
	if run == nil {
		t.Fatal("run missing")
	}
	svc.flushRun(ctx, run)
	if got := fc.lastUpdated(); !strings.Contains(got, "world") {
		t.Fatalf("updated text = %q", got)
	}

	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})
	got := fc.lastUpdated()
	if !strings.Contains(got, "完成") {
		t.Fatalf("final text = %q", got)
	}
	sess.mu.Lock()
	if sess.run != nil {
		t.Fatal("run was not cleared")
	}
	sess.mu.Unlock()
}

func TestPromptKeepsEveryTextPartOfOneAssistantMessage(t *testing.T) {
	svc, _, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("hello")); err != nil {
		t.Fatalf("handle: %v", err)
	}

	// OpenCode 2.x puts multiple text blocks in one assistant message and
	// distinguishes them with ordinal.
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventTextDelta, SessionID: "ses_1", AssistantMessageID: "msg_1", TextID: "text:0", Delta: "我先看一下",
	})
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventText, SessionID: "ses_1", AssistantMessageID: "msg_1", TextID: "text:0", Text: "我先看一下",
	})
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventToolCalled, SessionID: "ses_1", ToolCallID: "call_1", Tool: "read",
		Text: `{"filePath":"a.go"}`,
	})
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventTextDelta, SessionID: "ses_1", AssistantMessageID: "msg_1", TextID: "text:1", Delta: "改好了",
	})
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventText, SessionID: "ses_1", AssistantMessageID: "msg_1", TextID: "text:1", Text: "改好了",
	})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})

	final := fc.lastUpdatedMsg()
	if !strings.Contains(final.Text, "我先看一下") || !strings.Contains(final.Text, "改好了") {
		t.Fatalf("final text lost a text block: %q", final.Text)
	}
}

func TestPromptKeepsTextFromEveryAssistantMessage(t *testing.T) {
	svc, _, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("hello")); err != nil {
		t.Fatalf("handle: %v", err)
	}

	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventTextDelta, SessionID: "ses_1", AssistantMessageID: "msg_1", Delta: "我先看一下",
	})
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventText, SessionID: "ses_1", AssistantMessageID: "msg_1", Text: "我先看一下",
	})
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventToolCalled, SessionID: "ses_1", ToolCallID: "call_1", Tool: "read",
		Text: `{"filePath":"a.go"}`,
	})
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventTextDelta, SessionID: "ses_1", AssistantMessageID: "msg_2", Delta: "改好了",
	})
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventText, SessionID: "ses_1", AssistantMessageID: "msg_2", Text: "改好了",
	})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})

	final := fc.lastUpdatedMsg()
	if !strings.Contains(final.Text, "我先看一下") || !strings.Contains(final.Text, "改好了") {
		t.Fatalf("final text lost an assistant message: %q", final.Text)
	}
	if strings.Index(final.Text, "我先看一下") > strings.Index(final.Text, "改好了") {
		t.Fatalf("assistant messages out of order: %q", final.Text)
	}
}

func TestPromptRepeatedTextEndedDoesNotDuplicate(t *testing.T) {
	svc, _, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("hello")); err != nil {
		t.Fatalf("handle: %v", err)
	}
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventTextDelta, SessionID: "ses_1", AssistantMessageID: "msg_1", Delta: "完整",
	})
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventText, SessionID: "ses_1", AssistantMessageID: "msg_1", Text: "完整内容",
	})
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventText, SessionID: "ses_1", AssistantMessageID: "msg_1", Text: "完整内容",
	})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})

	final := fc.lastUpdatedMsg()
	if got := strings.Count(final.Text, "完整内容"); got != 1 || strings.Contains(final.Text, "完整完整") {
		t.Fatalf("text-ended duplicated the message: %q", final.Text)
	}
}

func TestResyncKeepsEveryAssistantMessageOfTheTurn(t *testing.T) {
	svc, fa, _, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("hello")); err != nil {
		t.Fatalf("handle: %v", err)
	}
	fa.mu.Lock()
	fa.msgs = []agent.Message{
		{Role: "user", Text: "old"},
		{Role: "assistant", Text: "old answer"},
		{Role: "user", Text: "hello"},
		{Role: "assistant", Text: "我先看一下"},
		{Role: "assistant", Text: "改好了"},
	}
	fa.mu.Unlock()

	svc.resync(ctx)

	sess := svc.sessions["feishu|ou_1|chat_1|"]
	if sess == nil {
		t.Fatal("session state missing")
	}
	sess.mu.Lock()
	run := sess.run
	text := ""
	if run != nil {
		text = run.text
	}
	sess.mu.Unlock()
	if run == nil {
		t.Fatal("run missing")
	}
	if strings.Contains(text, "old answer") {
		t.Fatalf("resync leaked a previous turn: %q", text)
	}
	if !strings.Contains(text, "我先看一下") || !strings.Contains(text, "改好了") {
		t.Fatalf("resync lost an assistant message: %q", text)
	}
}

func TestRunStatsInTitleAndFooter(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	fa.mu.Lock()
	fa.providers = []agent.Provider{{
		ID: "deepseek",
		Models: []agent.Model{{
			ID: "deepseek-flash", Name: "DeepSeek Flash", ContextLimit: 1_000_000,
		}},
	}}
	fa.sessionUsage = agent.SessionUsage{
		Cost:  0.020,
		Model: agent.ModelRef{ProviderID: "deepseek", ID: "deepseek-flash"},
	}
	fa.mu.Unlock()

	if err := svc.Handle(ctx, inbound("hello")); err != nil {
		t.Fatalf("handle: %v", err)
	}
	// The live 2.4.4 stream reports per-step tokens on session.step.ended;
	// message.updated is not emitted for every step.
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventStepUsage, SessionID: "ses_1", AssistantMessageID: "msg_1",
		Tokens: agent.TokenUsage{
			Input: 2000, Output: 400, Reasoning: 400,
			Cache: agent.CacheUsage{Read: 16000},
		},
	})
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventUsage, SessionID: "ses_1", Cost: 0.023,
	})

	sess := svc.sessions["feishu|ou_1|chat_1|"]
	if sess == nil {
		t.Fatal("session state missing")
	}
	sess.mu.Lock()
	run := sess.run
	sess.mu.Unlock()
	if run == nil {
		t.Fatal("run missing")
	}
	svc.flushRun(ctx, run)
	updated := fc.lastUpdatedMsg()
	if updated.Title != "⏳ DeepSeek Flash · 2% · 会话 $0.023" {
		t.Fatalf("running title = %q", updated.Title)
	}
	if updated.Footer != "上下文 18.8K/1M · 缓存 89% · 本轮 $0.003" {
		t.Fatalf("running footer = %q", updated.Footer)
	}

	sess.mu.Lock()
	run.started = time.Now().Add(-2 * time.Second)
	sess.mu.Unlock()
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})
	final := fc.lastUpdatedMsg()
	if final.Title != "✅ DeepSeek Flash · 2% · 会话 $0.023" {
		t.Fatalf("final title = %q", final.Title)
	}
	if !strings.Contains(final.Footer, "本轮 $0.003") || !strings.Contains(final.Footer, "用时 2s") {
		t.Fatalf("final footer = %q", final.Footer)
	}
}

func TestModelCatalogRetriesAfterEmptyResponse(t *testing.T) {
	svc, fa, _, _ := newTestService(t)
	fa.mu.Lock()
	fa.providerBatches = [][]agent.Provider{
		nil,
		{{
			ID: "deepseek",
			Models: []agent.Model{{
				ID: "deepseek-flash", Name: "DeepSeek Flash", ContextLimit: 1_000_000,
			}},
		}},
	}
	fa.mu.Unlock()

	ctx := context.Background()
	svc.loadModels(ctx)
	if svc.modelsLoaded {
		t.Fatal("an empty catalog must not be cached as loaded")
	}
	svc.loadModels(ctx)
	if !svc.modelsLoaded {
		t.Fatal("the catalog was not retried")
	}
	info := svc.lookupModel(agent.ModelRef{ProviderID: "deepseek", ID: "deepseek-flash"})
	if info.name != "DeepSeek Flash" || info.contextLimit != 1_000_000 {
		t.Fatalf("lookupModel = %+v", info)
	}
}

func TestRunStatsRecoverAfterEmptyCatalog(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	fa.mu.Lock()
	fa.providerBatches = [][]agent.Provider{
		nil,
		{{
			ID: "deepseek",
			Models: []agent.Model{{
				ID: "deepseek-flash", Name: "DeepSeek Flash", ContextLimit: 1_000_000,
			}},
		}},
	}
	fa.sessionUsage = agent.SessionUsage{
		Cost:  0.020,
		Model: agent.ModelRef{ProviderID: "deepseek", ID: "deepseek-flash"},
	}
	fa.mu.Unlock()

	if err := svc.Handle(ctx, inbound("hello")); err != nil {
		t.Fatalf("handle: %v", err)
	}
	sess := svc.sessions["feishu|ou_1|chat_1|"]
	if sess == nil {
		t.Fatal("session state missing")
	}
	sess.mu.Lock()
	if sess.modelName != "deepseek-flash" || sess.contextMax != 0 {
		t.Fatalf("expected fallback model, got name=%q contextMax=%d", sess.modelName, sess.contextMax)
	}
	sess.mu.Unlock()

	// The next catalog load succeeds; the following step must repair the
	// cached fallback instead of leaving the title without a percentage.
	svc.loadModels(ctx)
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventStepUsage, SessionID: "ses_1", AssistantMessageID: "msg_1",
		Model: agent.ModelRef{ProviderID: "deepseek", ID: "deepseek-flash"},
		Tokens: agent.TokenUsage{
			Input: 2000, Output: 400, Reasoning: 400,
			Cache: agent.CacheUsage{Read: 16000},
		},
	})
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventUsage, SessionID: "ses_1", Cost: 0.023,
	})

	sess.mu.Lock()
	run := sess.run
	sess.mu.Unlock()
	if run == nil {
		t.Fatal("run missing")
	}
	svc.flushRun(ctx, run)
	if title := fc.lastUpdatedMsg().Title; title != "⏳ DeepSeek Flash · 2% · 会话 $0.023" {
		t.Fatalf("title = %q", title)
	}
}

func TestNewKernelResetsUsageStats(t *testing.T) {
	svc, fa, _, ctx := newTestService(t)
	fa.mu.Lock()
	fa.providers = []agent.Provider{{
		ID: "deepseek",
		Models: []agent.Model{{
			ID: "deepseek-flash", Name: "DeepSeek Flash", ContextLimit: 1_000_000,
		}},
	}}
	fa.mu.Unlock()
	if err := svc.Handle(ctx, inbound("hello")); err != nil {
		t.Fatalf("handle: %v", err)
	}
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventMessageDone, SessionID: "ses_1", AssistantMessageID: "msg_1",
		Model:  agent.ModelRef{ProviderID: "deepseek", ID: "deepseek-flash"},
		Tokens: agent.TokenUsage{Input: 100, Output: 50},
	})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventUsage, SessionID: "ses_1", Cost: 0.01})

	sess := svc.sessions["feishu|ou_1|chat_1|"]
	if err := svc.clearKernel(ctx, sess); err != nil {
		t.Fatalf("clear kernel: %v", err)
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.usageKnown || sess.lastTokensKnown || sess.modelName != "" || sess.contextMax != 0 {
		t.Fatalf("usage was not reset: usage=%+v tokens=%+v model=%q max=%d",
			sess.usage, sess.lastTokens, sess.modelName, sess.contextMax)
	}
}

func TestBuildOutboundSections(t *testing.T) {
	run := &runState{
		status:  "running",
		started: time.Now().Add(-3 * time.Second),
		text:    "正文",
		tools: []*toolLine{
			{Tool: "bash", Input: `{"command":"go test ./..."}`, Status: "done"},
			{Tool: "read", Input: `{"filePath":"main.go"}`, Status: "failed", Error: "permission denied"},
		},
	}
	out := buildOutbound(run)
	if out.Title != "⏳ 执行中" || out.Tone != domain.ToneRunning {
		t.Fatalf("title/tone = %q/%q", out.Title, out.Tone)
	}
	if out.Text != "正文" || len(out.Tools) != 2 || out.ToolCount != 2 {
		t.Fatalf("outbound = %+v", out)
	}
	if out.Tools[0].Label != "运行命令" || out.Tools[0].Summary != "go test ./..." || out.Tools[0].Status != domain.ToolDone {
		t.Fatalf("first tool = %+v", out.Tools[0])
	}
	if out.Tools[1].Status != domain.ToolFailed || out.Tools[1].Detail != "permission denied" {
		t.Fatalf("second tool = %+v", out.Tools[1])
	}

	run.status = "done"
	run.final = true
	run.tools = nil
	for i := 0; i < 8; i++ {
		run.tools = append(run.tools, &toolLine{Tool: "bash", Input: `{"command":"true"}`, Status: "done"})
	}
	out = buildOutbound(run)
	if out.Title != "✅ 已完成" || out.Tone != domain.ToneSuccess {
		t.Fatalf("final title/tone = %q/%q", out.Title, out.Tone)
	}
	if len(out.Tools) != 6 || out.ToolCount != 8 {
		t.Fatalf("tool window = %d/%d", len(out.Tools), out.ToolCount)
	}
	if out.Footer == "" {
		t.Fatal("final footer should contain elapsed time")
	}
}

func TestApprovalResolves(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("deploy")); err != nil {
		t.Fatal(err)
	}
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventPermission, SessionID: "ses_1",
		Permission: &agent.Permission{ID: "per_1", SessionID: "ses_1", Tool: "bash", Summary: "rm -rf build"},
	})
	sent := fc.lastSent()
	if sent.Approval == nil || sent.Approval.Tool != "bash" {
		t.Fatalf("approval message = %+v", sent)
	}
	approvalID := sent.Approval.ID
	if err := svc.Handle(ctx, domain.Inbound{
		Kind:     domain.InboundApproval,
		Platform: domain.PlatformFeishu,
		EventID:  "approval-1",
		UserID:   "ou_1",
		ChatID:   "chat_1",
		Approval: &domain.ApprovalDecision{ApprovalID: approvalID, Decision: domain.DecisionOnce},
	}); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	defer fa.mu.Unlock()
	if len(fa.resolves) != 1 || fa.resolves[0].Decision != "once" {
		t.Fatalf("resolves = %+v", fa.resolves)
	}
}

func TestApprovalReusesToolRow(t *testing.T) {
	svc, _, _, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("deploy")); err != nil {
		t.Fatal(err)
	}
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventToolCalled, SessionID: "ses_1", ToolCallID: "call_write_1",
		Tool: "Write", Text: `{"file_path":"/tmp/demo.txt","content":"hi"}`,
	})
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventPermission, SessionID: "ses_1",
		Permission: &agent.Permission{
			ID: "req_1", SessionID: "ses_1", CallID: "call_write_1",
			Tool: "Write", Summary: `{"file_path":"/tmp/demo.txt","content":"hi"}`,
		},
	})
	sess := svc.sessions["feishu|ou_1|chat_1|"]
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.run == nil || len(sess.run.tools) != 1 {
		t.Fatalf("tool rows = %+v", sess.run)
	}
	row := sess.run.tools[0]
	if row.CallID != "call_write_1" || row.Tool != "Write" || row.Status != "waiting" {
		t.Fatalf("tool row = %+v", row)
	}
}

func TestFormReusesToolRow(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("ask")); err != nil {
		t.Fatal(err)
	}
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventToolCalled, SessionID: "ses_1", ToolCallID: "call_ask_1",
		Tool: "AskUserQuestion", Text: `{"questions":[{"question":"Which fruit?"}]}`,
	})
	form := agent.Form{
		ID: "req_ask_1", SessionID: "ses_1", CallID: "call_ask_1", Title: "Fruit",
		Fields: []agent.FormField{{
			Key: "q0", Title: "Which fruit?", Type: "string", Required: true,
			Options: []agent.FormOption{{Value: "Apple", Label: "Apple"}, {Value: "Banana", Label: "Banana"}},
		}},
	}
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventQuestion, SessionID: "ses_1", ID: form.ID, Form: &form})
	sess := svc.sessions["feishu|ou_1|chat_1|"]
	sess.mu.Lock()
	if sess.run == nil || len(sess.run.tools) != 1 {
		sess.mu.Unlock()
		t.Fatalf("tool rows = %+v", sess.run)
	}
	row := sess.run.tools[0]
	if row.CallID != "call_ask_1" || row.Tool != "question" || row.Status != "waiting" {
		sess.mu.Unlock()
		t.Fatalf("tool row = %+v", row)
	}
	sess.mu.Unlock()

	sent := fc.lastSent()
	if sent.Form == nil {
		t.Fatal("form prompt not sent")
	}
	if err := svc.Handle(ctx, formChoice(sent.Form.ID, 0, 0)); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	if len(fa.replies) != 1 || fa.replies[0].FormID != "req_ask_1" || fa.replies[0].Answer["q0"] != "Apple" {
		fa.mu.Unlock()
		t.Fatalf("replies = %+v", fa.replies)
	}
	fa.mu.Unlock()
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if len(sess.run.tools) != 1 || sess.run.tools[0].Status != "done" {
		t.Fatalf("resolved tool row = %+v", sess.run.tools)
	}
}

func TestQuestionIsCancelled(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("do something")); err != nil {
		t.Fatal(err)
	}
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventQuestion, SessionID: "ses_1", ID: "form_1", Text: "Pick one",
	})
	fa.mu.Lock()
	if len(fa.forms) != 1 || fa.forms[0] != "ses_1:form_1" {
		t.Fatalf("forms = %+v", fa.forms)
	}
	fa.mu.Unlock()
	if got := fc.lastSent().Text; !strings.Contains(got, "交互输入") {
		t.Fatalf("notice = %q", got)
	}
}

func webSearchForm() agent.Form {
	return agent.Form{
		ID: "frm_1", SessionID: "ses_1", Title: "Web Search",
		Fields: []agent.FormField{{
			Key: "choice", Description: "Allow OpenCode to search the web?", Type: "string", Required: true,
			Options: []agent.FormOption{
				{Value: "allow", Label: "Allow search"},
				{Value: "disable", Label: "Disable web search"},
			},
		}},
	}
}

func formChoice(id string, field, option int) domain.Inbound {
	return domain.Inbound{
		Kind:     domain.InboundForm,
		Platform: domain.PlatformFeishu,
		EventID:  fmt.Sprintf("form-%d-%d-%d", field, option, time.Now().UnixNano()),
		UserID:   "ou_1",
		ChatID:   "chat_1",
		Form: &domain.FormChoice{
			FormID: id, FieldIndex: field, OptionIndex: option, Action: domain.FormChoose,
		},
	}
}

func TestSingleFieldFormResolves(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("search")); err != nil {
		t.Fatal(err)
	}
	form := webSearchForm()
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventQuestion, SessionID: "ses_1", ID: form.ID, Form: &form})

	sent := fc.lastSent()
	if sent.Form == nil || len(sent.Form.Fields) != 1 {
		t.Fatalf("form prompt = %+v", sent.Form)
	}
	if sent.Form.SubmitAllowed {
		t.Fatal("single-field form should not ask for a separate submit")
	}
	if err := svc.Handle(ctx, formChoice(sent.Form.ID, 0, 1)); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	if len(fa.replies) != 1 || fa.replies[0].Answer["choice"] != "disable" {
		t.Fatalf("replies = %+v", fa.replies)
	}
	fa.mu.Unlock()
	updated := fc.lastUpdatedMsg()
	if updated.Title != "✅ 已提交" || !strings.Contains(updated.Text, "Disable web search") || !updated.ClearKeyboard {
		t.Fatalf("resolved form = %+v", updated)
	}
}

func TestFormResolutionKeepsCallbackContext(t *testing.T) {
	svc, _, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("search")); err != nil {
		t.Fatal(err)
	}
	form := webSearchForm()
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventQuestion, SessionID: "ses_1", ID: form.ID, Form: &form})
	id := fc.lastSent().Form.ID

	callbackCtx := context.WithValue(context.Background(), callbackMarkerKey{}, true)
	if err := svc.Handle(callbackCtx, formChoice(id, 0, 0)); err != nil {
		t.Fatal(err)
	}
	marked, found := fc.markerFor("✅ 已提交")
	if !found {
		t.Fatal("form resolution update not sent")
	}
	if !marked {
		t.Fatal("form resolution update dropped the callback context")
	}
}

func TestMultiFieldFormSelectionAndSubmit(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("pick")); err != nil {
		t.Fatal(err)
	}
	form := agent.Form{
		ID: "frm_2", SessionID: "ses_1", Title: "Pick options",
		Fields: []agent.FormField{
			{Key: "a", Title: "Field A", Type: "string", Required: true, Options: []agent.FormOption{{Value: "a1", Label: "A1"}, {Value: "a2", Label: "A2"}}},
			{Key: "b", Title: "Field B", Type: "string", Required: true, Options: []agent.FormOption{{Value: "b1", Label: "B1"}, {Value: "b2", Label: "B2"}}},
		},
	}
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventQuestion, SessionID: "ses_1", ID: form.ID, Form: &form})
	id := fc.lastSent().Form.ID
	if fc.lastSent().Form.SubmitAllowed {
		t.Fatal("submit should be hidden before required fields are answered")
	}

	if err := svc.Handle(ctx, formChoice(id, 0, 0)); err != nil {
		t.Fatal(err)
	}
	partial := fc.lastUpdatedMsg().Form
	if partial == nil || !partial.Fields[0].Options[0].Selected || partial.SubmitAllowed {
		t.Fatalf("partial form = %+v", partial)
	}
	fa.mu.Lock()
	if len(fa.replies) != 0 {
		t.Fatalf("partial selection should not reply: %+v", fa.replies)
	}
	fa.mu.Unlock()

	earlySubmit := domain.Inbound{
		Kind: domain.InboundForm, Platform: domain.PlatformFeishu, EventID: "form-early-submit",
		UserID: "ou_1", ChatID: "chat_1",
		Form: &domain.FormChoice{FormID: id, Action: domain.FormSubmit},
	}
	if err := svc.Handle(ctx, earlySubmit); err != nil {
		t.Fatal(err)
	}
	if got := fc.lastSent().Text; !strings.Contains(got, "必填项") {
		t.Fatalf("early submit notice = %q", got)
	}
	fa.mu.Lock()
	if len(fa.replies) != 0 {
		t.Fatalf("early submit should not reply: %+v", fa.replies)
	}
	fa.mu.Unlock()

	if err := svc.Handle(ctx, formChoice(id, 1, 1)); err != nil {
		t.Fatal(err)
	}
	ready := fc.lastUpdatedMsg().Form
	if ready == nil || !ready.SubmitAllowed || !ready.Fields[1].Options[1].Selected {
		t.Fatalf("ready form = %+v", ready)
	}

	submit := domain.Inbound{
		Kind: domain.InboundForm, Platform: domain.PlatformFeishu, EventID: "form-submit",
		UserID: "ou_1", ChatID: "chat_1",
		Form: &domain.FormChoice{FormID: id, Action: domain.FormSubmit},
	}
	if err := svc.Handle(ctx, submit); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	defer fa.mu.Unlock()
	if len(fa.replies) != 1 {
		t.Fatalf("replies = %+v", fa.replies)
	}
	answer := fa.replies[0].Answer
	if answer["a"] != "a1" || answer["b"] != "b2" {
		t.Fatalf("answer = %+v", answer)
	}
}

func TestCustomOptionFormIsSupported(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("ask")); err != nil {
		t.Fatal(err)
	}
	form := agent.Form{
		ID: "frm_custom", SessionID: "ses_1", Title: "Questions",
		Fields: []agent.FormField{
			{Key: "q0", Title: "任务类型", Description: "你今天想让我帮你做哪类事情？", Type: "string", Required: true, Custom: true, Options: []agent.FormOption{
				{Value: "写代码 / 改功能", Label: "写代码 / 改功能"},
				{Value: "看代码 / 理清逻辑", Label: "看代码 / 理清逻辑"},
			}},
			{Key: "q1", Title: "协作风格", Description: "你希望我用哪种方式跟你配合？", Type: "string", Required: true, Custom: true, Options: []agent.FormOption{
				{Value: "直接动手（推荐）", Label: "直接动手（推荐）"},
				{Value: "先给方案再执行", Label: "先给方案再执行"},
			}},
		},
	}
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventQuestion, SessionID: "ses_1", ID: form.ID, Form: &form})

	sent := fc.lastSent()
	if sent.Form == nil || len(sent.Form.Fields) != 2 {
		t.Fatalf("custom option form was not rendered: %+v", sent.Form)
	}
	id := sent.Form.ID
	if err := svc.Handle(ctx, formChoice(id, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, formChoice(id, 1, 1)); err != nil {
		t.Fatal(err)
	}
	submit := domain.Inbound{
		Kind: domain.InboundForm, Platform: domain.PlatformFeishu, EventID: "custom-submit",
		UserID: "ou_1", ChatID: "chat_1",
		Form: &domain.FormChoice{FormID: id, Action: domain.FormSubmit},
	}
	if err := svc.Handle(ctx, submit); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	defer fa.mu.Unlock()
	if len(fa.replies) != 1 || fa.replies[0].Answer["q0"] != "写代码 / 改功能" || fa.replies[0].Answer["q1"] != "先给方案再执行" {
		t.Fatalf("replies = %+v", fa.replies)
	}
}

func TestMultiselectFormToggleAndSubmit(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("ask")); err != nil {
		t.Fatal(err)
	}
	form := agent.Form{
		ID: "frm_multi", SessionID: "ses_1", Title: "Questions",
		Fields: []agent.FormField{{
			Key: "style", Title: "回复风格", Type: "multiselect", Required: true, MinItems: 1, MaxItems: 2,
			Options: []agent.FormOption{
				{Value: "a", Label: "A"},
				{Value: "b", Label: "B"},
				{Value: "c", Label: "C"},
			},
		}},
	}
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventQuestion, SessionID: "ses_1", ID: form.ID, Form: &form})
	prompt := fc.lastSent().Form
	if prompt == nil || !prompt.Fields[0].Multiple || prompt.SubmitAllowed {
		t.Fatalf("prompt = %+v", prompt)
	}
	id := prompt.ID

	choose := func(option int) {
		t.Helper()
		if err := svc.Handle(ctx, formChoice(id, 0, option)); err != nil {
			t.Fatal(err)
		}
	}

	choose(0)
	updated := fc.lastUpdatedMsg().Form
	if updated == nil || !updated.Fields[0].Options[0].Selected || !updated.SubmitAllowed {
		t.Fatalf("after first choice = %+v", updated)
	}
	fa.mu.Lock()
	if len(fa.replies) != 0 {
		t.Fatalf("multiselect must not auto-submit: %+v", fa.replies)
	}
	fa.mu.Unlock()

	choose(1)
	updated = fc.lastUpdatedMsg().Form
	if updated == nil || !updated.Fields[0].Options[0].Selected || !updated.Fields[0].Options[1].Selected {
		t.Fatalf("after second choice = %+v", updated)
	}

	choose(2)
	if got := fc.lastSent().Text; !strings.Contains(got, "最多选择 2 项") {
		t.Fatalf("maxItems notice = %q", got)
	}
	updated = fc.lastUpdatedMsg().Form
	if updated.Fields[0].Options[2].Selected {
		t.Fatalf("third option should not be selected: %+v", updated)
	}

	choose(0)
	updated = fc.lastUpdatedMsg().Form
	if updated.Fields[0].Options[0].Selected || !updated.Fields[0].Options[1].Selected {
		t.Fatalf("deselect failed: %+v", updated)
	}

	submit := domain.Inbound{
		Kind: domain.InboundForm, Platform: domain.PlatformFeishu, EventID: "multi-submit",
		UserID: "ou_1", ChatID: "chat_1",
		Form: &domain.FormChoice{FormID: id, Action: domain.FormSubmit},
	}
	if err := svc.Handle(ctx, submit); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	defer fa.mu.Unlock()
	if len(fa.replies) != 1 {
		t.Fatalf("replies = %+v", fa.replies)
	}
	values, ok := fa.replies[0].Answer["style"].([]string)
	if !ok || len(values) != 1 || values[0] != "b" {
		t.Fatalf("answer = %+v", fa.replies[0].Answer)
	}
}

func TestTelegramFormAsksFieldsOneAtATime(t *testing.T) {
	svc, fa, fc, ctx := newTestServiceForPlatform(t, domain.PlatformTelegram)
	if err := svc.Handle(ctx, telegramInbound("ask")); err != nil {
		t.Fatal(err)
	}
	form := agent.Form{
		ID: "frm_seq", SessionID: "ses_1", Title: "Questions",
		Fields: []agent.FormField{
			{Key: "q0", Title: "下一步意图", Type: "string", Required: true, Options: []agent.FormOption{
				{Value: "a1", Label: "A1"}, {Value: "a2", Label: "A2"},
			}},
			{Key: "q1", Title: "回复风格", Type: "multiselect", Required: true, Options: []agent.FormOption{
				{Value: "b1", Label: "B1"}, {Value: "b2", Label: "B2"},
			}},
		},
	}
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventQuestion, SessionID: "ses_1", ID: form.ID, Form: &form})

	first := fc.lastSent()
	if first.Form == nil || len(first.Form.Fields) != 1 {
		t.Fatalf("first prompt = %+v", first.Form)
	}
	if first.Form.Fields[0].Title != "下一步意图" || first.Form.Fields[0].Index != 0 {
		t.Fatalf("first field = %+v", first.Form.Fields[0])
	}
	if first.Form.SubmitAllowed || first.Form.SubmitLabel != "下一题" {
		t.Fatalf("first submit = %+v", first.Form)
	}
	if strings.Contains(first.Text, "回复风格") {
		t.Fatalf("second field leaked into the first step: %q", first.Text)
	}
	id := first.Form.ID

	if err := svc.Handle(ctx, telegramFormAction(id, 0, 0, domain.FormChoose)); err != nil {
		t.Fatal(err)
	}
	answered := fc.lastUpdatedMsg().Form
	if answered == nil || len(answered.Fields) != 1 || !answered.Fields[0].Options[0].Selected {
		t.Fatalf("answered first field = %+v", answered)
	}
	if !answered.SubmitAllowed || answered.SubmitLabel != "下一题" {
		t.Fatalf("first field submit = %+v", answered)
	}
	fa.mu.Lock()
	if len(fa.replies) != 0 {
		t.Fatalf("telegram must not submit before the last field: %+v", fa.replies)
	}
	fa.mu.Unlock()

	if err := svc.Handle(ctx, telegramFormAction(id, 0, 0, domain.FormSubmit)); err != nil {
		t.Fatal(err)
	}
	second := fc.lastUpdatedMsg().Form
	if second == nil || len(second.Fields) != 1 {
		t.Fatalf("second prompt = %+v", second)
	}
	if second.Fields[0].Title != "回复风格" || second.Fields[0].Index != 1 || !second.Fields[0].Multiple {
		t.Fatalf("second field = %+v", second.Fields[0])
	}
	if second.SubmitAllowed || second.SubmitLabel != "提交" {
		t.Fatalf("second submit before answer = %+v", second)
	}
	if strings.Contains(fc.lastUpdatedMsg().Text, "下一步意图") {
		t.Fatalf("first field leaked into the second step: %q", fc.lastUpdatedMsg().Text)
	}

	if err := svc.Handle(ctx, telegramFormAction(id, 1, 0, domain.FormChoose)); err != nil {
		t.Fatal(err)
	}
	last := fc.lastUpdatedMsg().Form
	if last == nil || !last.Fields[0].Options[0].Selected || !last.SubmitAllowed || last.SubmitLabel != "提交" {
		t.Fatalf("last field = %+v", last)
	}

	if err := svc.Handle(ctx, telegramFormAction(id, 0, 0, domain.FormSubmit)); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	defer fa.mu.Unlock()
	if len(fa.replies) != 1 {
		t.Fatalf("replies = %+v", fa.replies)
	}
	if fa.replies[0].Answer["q0"] != "a1" {
		t.Fatalf("q0 = %+v", fa.replies[0].Answer)
	}
	values, ok := fa.replies[0].Answer["q1"].([]string)
	if !ok || len(values) != 1 || values[0] != "b1" {
		t.Fatalf("q1 = %+v", fa.replies[0].Answer)
	}
}

func TestBooleanFormAnswer(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("ask")); err != nil {
		t.Fatal(err)
	}
	form := agent.Form{
		ID: "frm_bool", SessionID: "ses_1", Title: "Confirm",
		Fields: []agent.FormField{{
			Key: "ok", Title: "继续", Type: "boolean", Required: true,
			Options: []agent.FormOption{{Value: "true", Label: "是"}, {Value: "false", Label: "否"}},
		}},
	}
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventQuestion, SessionID: "ses_1", ID: form.ID, Form: &form})
	id := fc.lastSent().Form.ID
	if err := svc.Handle(ctx, formChoice(id, 0, 1)); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	defer fa.mu.Unlock()
	if len(fa.replies) != 1 {
		t.Fatalf("replies = %+v", fa.replies)
	}
	if answer, ok := fa.replies[0].Answer["ok"].(bool); !ok || answer {
		t.Fatalf("boolean answer = %+v", fa.replies[0].Answer)
	}
}

func TestUnsupportedFormIsCancelled(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("ask")); err != nil {
		t.Fatal(err)
	}
	form := agent.Form{
		ID: "frm_3", SessionID: "ses_1", Title: "Text input",
		Fields: []agent.FormField{{Key: "name", Title: "Name", Type: "string", Required: true}},
	}
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventQuestion, SessionID: "ses_1", ID: form.ID, Form: &form})
	fa.mu.Lock()
	if len(fa.forms) != 1 || fa.forms[0] != "ses_1:frm_3" {
		t.Fatalf("cancel calls = %+v", fa.forms)
	}
	fa.mu.Unlock()
	if got := fc.lastSent().Text; !strings.Contains(got, "暂不支持") {
		t.Fatalf("notice = %q", got)
	}
}

func TestFormTimeoutCancels(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	svc.cfg.Workbench.ApprovalTimeout = 150 * time.Millisecond
	if err := svc.Handle(ctx, inbound("search")); err != nil {
		t.Fatal(err)
	}
	form := webSearchForm()
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventQuestion, SessionID: "ses_1", ID: form.ID, Form: &form})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if fc.lastUpdatedMsg().Title == "⌛ 表单已超时" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if title := fc.lastUpdatedMsg().Title; title != "⌛ 表单已超时" {
		t.Fatalf("timeout card = %q", title)
	}
	fa.mu.Lock()
	cancelled := len(fa.forms) > 0
	fa.mu.Unlock()
	if !cancelled {
		t.Fatal("form was not cancelled on timeout")
	}
}

func TestFormInvalidatedWhenRunFinishes(t *testing.T) {
	svc, _, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("search")); err != nil {
		t.Fatal(err)
	}
	form := webSearchForm()
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventQuestion, SessionID: "ses_1", ID: form.ID, Form: &form})

	sess := svc.sessions["feishu|ou_1|chat_1|"]
	if sess == nil {
		t.Fatal("session missing")
	}
	sess.mu.Lock()
	run := sess.run
	sess.mu.Unlock()
	if run == nil {
		t.Fatal("run missing")
	}
	svc.finishRun(ctx, sess, run, "done", "")
	if title := fc.lastUpdatedMsg().Title; title != "⏹ 表单已失效" {
		t.Fatalf("cleanup card = %q", title)
	}
}

func TestUnauthorizedIsDenied(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	in := inbound("hello")
	in.UserID = "ou_evil"
	if err := svc.Handle(ctx, in); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	if len(fa.prompts) != 0 {
		t.Fatalf("unauthorized prompt was forwarded: %+v", fa.prompts)
	}
	fa.mu.Unlock()
	sent := fc.lastSent()
	if got := sent.Title + sent.Text; !strings.Contains(got, "未授权") {
		t.Fatalf("notice = %q", got)
	}
}

func TestCompactCommand(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("hello")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("/stop")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("/compact")); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	if len(fa.compacts) != 1 || fa.compacts[0] != "ses_1" {
		t.Fatalf("compacts = %+v", fa.compacts)
	}
	prompts := len(fa.prompts)
	fa.mu.Unlock()
	if got := fc.lastSent().Text; !strings.Contains(got, "已开始压缩") {
		t.Fatalf("ack = %q", got)
	}

	// Prompts must wait while the kernel summarizes; otherwise the
	// compaction execution's idle event can close the new run.
	if err := svc.Handle(ctx, inbound("blocked")); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	if len(fa.prompts) != prompts {
		t.Fatalf("prompt was forwarded during compaction: %+v", fa.prompts)
	}
	fa.mu.Unlock()
	if got := fc.lastSent().Text; !strings.Contains(got, "正在压缩") {
		t.Fatalf("busy notice = %q", got)
	}

	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventCompactionStarted, SessionID: "ses_1"})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventCompactionEnded, SessionID: "ses_1"})
	if got := fc.lastSent().Text; !strings.Contains(got, "压缩完成") {
		t.Fatalf("completion notice = %q", got)
	}
	// The compaction execution emits its own idle; consuming it opens the
	// prompt gate without touching the next turn.
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, Status: "execution.succeeded", SessionID: "ses_1"})
	if err := svc.Handle(ctx, inbound("after")); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	if len(fa.prompts) != prompts+1 {
		t.Fatalf("prompt after compaction was not forwarded: %+v", fa.prompts)
	}
	fa.mu.Unlock()
}

func TestCompactFailures(t *testing.T) {
	t.Run("no kernel session", func(t *testing.T) {
		svc, fa, fc, ctx := newTestService(t)
		if err := svc.Handle(ctx, inbound("/compact")); err != nil {
			t.Fatal(err)
		}
		fa.mu.Lock()
		defer fa.mu.Unlock()
		if len(fa.compacts) != 0 {
			t.Fatalf("compacts = %+v", fa.compacts)
		}
		if got := fc.lastSent().Text; !strings.Contains(got, "没有可压缩") {
			t.Fatalf("notice = %q", got)
		}
	})

	t.Run("running run", func(t *testing.T) {
		svc, fa, fc, ctx := newTestService(t)
		if err := svc.Handle(ctx, inbound("hello")); err != nil {
			t.Fatal(err)
		}
		if err := svc.Handle(ctx, inbound("/compact")); err != nil {
			t.Fatal(err)
		}
		fa.mu.Lock()
		defer fa.mu.Unlock()
		if len(fa.compacts) != 0 {
			t.Fatalf("compacts = %+v", fa.compacts)
		}
		if got := fc.lastSent().Text; !strings.Contains(got, "还在执行") {
			t.Fatalf("notice = %q", got)
		}
	})

	t.Run("kernel unsupported", func(t *testing.T) {
		svc, fa, fc, ctx := newTestService(t)
		if err := svc.Handle(ctx, inbound("hello")); err != nil {
			t.Fatal(err)
		}
		if err := svc.Handle(ctx, inbound("/stop")); err != nil {
			t.Fatal(err)
		}
		fa.mu.Lock()
		fa.compactErr = agent.ErrCompactUnsupported
		fa.mu.Unlock()
		if err := svc.Handle(ctx, inbound("/compact")); err != nil {
			t.Fatal(err)
		}
		if got := fc.lastSent().Text; !strings.Contains(got, "不支持") {
			t.Fatalf("notice = %q", got)
		}
		sess := svc.sessions["feishu|ou_1|chat_1|"]
		sess.mu.Lock()
		defer sess.mu.Unlock()
		if sess.compacting {
			t.Fatal("compaction gate stayed closed after a request error")
		}
	})

	t.Run("nothing to compact", func(t *testing.T) {
		for _, errMsg := range []string{"Nothing to compact yet", "Not enough messages to compact."} {
			svc, _, fc, ctx := newTestService(t)
			if err := svc.Handle(ctx, inbound("hello")); err != nil {
				t.Fatal(err)
			}
			if err := svc.Handle(ctx, inbound("/stop")); err != nil {
				t.Fatal(err)
			}
			if err := svc.Handle(ctx, inbound("/compact")); err != nil {
				t.Fatal(err)
			}
			svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventCompactionStarted, SessionID: "ses_1"})
			svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventCompactionFailed, SessionID: "ses_1", Error: errMsg})
			if got := fc.lastSent().Text; !strings.Contains(got, "不需要压缩") {
				t.Fatalf("%q failure notice = %q", errMsg, got)
			}
		}
	})
}

func TestClearCommandResetsKernelSession(t *testing.T) {
	svc, _, _, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("hello")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("/stop")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("/clear")); err != nil {
		t.Fatal(err)
	}
	sess := svc.sessions["feishu|ou_1|chat_1|"]
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.row.KernelSessionID != "" {
		t.Fatalf("kernel session was not cleared: %q", sess.row.KernelSessionID)
	}
}

func TestStopAndReset(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("hello")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("/stop")); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	if len(fa.aborts) != 1 || fa.aborts[0] != "ses_1" {
		t.Fatalf("aborts = %+v", fa.aborts)
	}
	fa.mu.Unlock()
	if got := fc.lastUpdated(); !strings.Contains(got, "停止") {
		t.Fatalf("final text = %q", got)
	}

	if err := svc.Handle(ctx, inbound("/new")); err != nil {
		t.Fatal(err)
	}
	sess := svc.sessions["feishu|ou_1|chat_1|"]
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.row.KernelSessionID != "" {
		t.Fatalf("kernel session was not cleared: %q", sess.row.KernelSessionID)
	}
}
