package service

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/agent/opencode"
	"github.com/ayxworxfr/coding-agent-workbench/internal/config"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
	"github.com/ayxworxfr/coding-agent-workbench/internal/store"
)

type fakeAgent struct {
	mu        sync.Mutex
	sessions  []string
	prompts   []string
	aborts    []string
	resolves  []resolveCall
	forms     []string
	stream    chan agent.Event
	nextID    int
	healthErr error
}

type resolveCall struct {
	Permission agent.Permission
	Decision   string
}

func (f *fakeAgent) Health(context.Context) (string, error) { return "test", f.healthErr }

func (f *fakeAgent) CreateSession(_ context.Context, title, directory string) (agent.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.sessions = append(f.sessions, title+"|"+directory)
	return agent.Session{ID: fmt.Sprintf("ses_%d", f.nextID), Title: title, Directory: directory}, nil
}

func (f *fakeAgent) Prompt(_ context.Context, sessionID, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prompts = append(f.prompts, sessionID+": "+text)
	return nil
}

func (f *fakeAgent) Abort(_ context.Context, sessionID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.aborts = append(f.aborts, sessionID)
	return nil
}

func (f *fakeAgent) ResolvePermission(_ context.Context, p agent.Permission, decision string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolves = append(f.resolves, resolveCall{Permission: p, Decision: decision})
	return nil
}

func (f *fakeAgent) CancelForm(_ context.Context, sessionID, formID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forms = append(f.forms, sessionID+":"+formID)
	return nil
}

func (f *fakeAgent) Messages(context.Context, string) ([]agent.Message, error) { return nil, nil }
func (f *fakeAgent) ListProviders(context.Context) ([]agent.Provider, error)   { return nil, nil }
func (f *fakeAgent) SetAuth(context.Context, string, string) error             { return nil }
func (f *fakeAgent) Stream(context.Context) <-chan agent.Event                 { return f.stream }

type fakeChannel struct {
	mu      sync.Mutex
	sent    []domain.Outbound
	updated []domain.Outbound
	nextID  int
}

func (f *fakeChannel) Name() domain.Platform { return domain.PlatformFeishu }
func (f *fakeChannel) Run(ctx context.Context, _ domain.Handler) error {
	<-ctx.Done()
	return ctx.Err()
}
func (f *fakeChannel) Send(_ context.Context, chat domain.ChatRef, msg domain.Outbound) (domain.MessageRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.sent = append(f.sent, msg)
	return domain.MessageRef{ChatRef: chat, MessageID: fmt.Sprintf("m%d", f.nextID)}, nil
}
func (f *fakeChannel) Update(_ context.Context, _ domain.MessageRef, msg domain.Outbound) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updated = append(f.updated, msg)
	return nil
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

func newTestService(t *testing.T) (*Service, *fakeAgent, *fakeChannel, context.Context) {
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
		Feishu: config.Feishu{AllowedOpenIDs: []string{"ou_1"}},
	}
	fa := &fakeAgent{stream: make(chan agent.Event, 32)}
	fc := &fakeChannel{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := New(cfg, log, st, fa, fc)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = st.Close()
	})
	return svc, fa, fc, ctx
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
		Type: opencode.EventTextDelta, SessionID: "ses_1", Delta: "world",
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

	svc.handleAgentEvent(ctx, agent.Event{Type: opencode.EventIdle, SessionID: "ses_1"})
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
		Type: opencode.EventPermission, SessionID: "ses_1",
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

func TestQuestionIsCancelled(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	if err := svc.Handle(ctx, inbound("do something")); err != nil {
		t.Fatal(err)
	}
	svc.handleAgentEvent(ctx, agent.Event{
		Type: opencode.EventQuestion, SessionID: "ses_1", ID: "form_1", Text: "Pick one",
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
