package service

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/config"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
	"github.com/ayxworxfr/coding-agent-workbench/internal/store"
)

type Service struct {
	cfg      config.Config
	log      *slog.Logger
	store    *store.Store
	agent    agent.Agent
	channels map[domain.Platform]domain.Channel

	mu       sync.Mutex
	sessions map[string]*sessionState
	byKernel map[string]*sessionState

	modelsMu     sync.Mutex
	catalog      *modelCatalog
	modelsLoaded bool

	approvalsMu sync.Mutex
	approvals   map[string]*pendingApproval

	formsMu sync.Mutex
	forms   map[string]*pendingForm

	unreachable map[int64]struct{}

	wg     sync.WaitGroup
	cancel context.CancelFunc

	ctxMu      sync.RWMutex
	runCtx     context.Context
	steerGrace time.Duration
}

func (s *Service) setRunContext(ctx context.Context) {
	s.ctxMu.Lock()
	s.runCtx = ctx
	s.ctxMu.Unlock()
}

// serviceContext returns the service lifecycle context. Unit tests construct a
// Service without Start, so fall back to a background context.
func (s *Service) serviceContext() context.Context {
	s.ctxMu.RLock()
	ctx := s.runCtx
	s.ctxMu.RUnlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

const (
	// A manual compaction blocks new prompts until its own execution idle
	// arrives. The timeouts only guard against a lost kernel event; they are
	// not the expected duration of compaction.
	compactTimeout   = 2 * time.Minute
	compactIdleGrace = 5 * time.Second
)

type sessionState struct {
	mu          sync.Mutex
	row         store.Session
	run         *runState
	starting    bool
	stopPending bool
	archiving   bool
	// preparing counts prompts downloading files/building jobs before they
	// either start or enter the queue. Exclusive commands and scheduled
	// prompts treat it as busy so the workdir cannot change under a job.
	preparing int
	queue     promptQueue

	// Manual compaction state, guarded by mu. The kernel runs compaction as
	// its own execution; prompts are held until that execution's idle event.
	compacting        bool
	compactStartedAt  time.Time
	compactSeenStart  bool
	compactResultSeen bool
	compactResultAt   time.Time

	// Guarded by mu. Usage is the kernel's cumulative session usage; the
	// remaining fields describe the latest assistant message and its model.
	usage           agent.SessionUsage
	usageKnown      bool
	lastTokens      agent.TokenUsage
	lastTokensKnown bool
	modelRef        agent.ModelRef
	modelName       string
	contextMax      int64
	free            bool
	lastActivityAt  time.Time
}

// isCompacting reports whether a manual compaction still owns the session.
// It clears state whose kernel events are overdue so a lost event cannot
// block prompts forever. Caller holds sess.mu.
func (sess *sessionState) isCompacting() bool {
	if !sess.compacting {
		return false
	}
	if time.Since(sess.compactStartedAt) >= compactTimeout ||
		(sess.compactResultSeen && time.Since(sess.compactResultAt) >= compactIdleGrace) {
		sess.clearCompactionLocked()
		return false
	}
	return true
}

// clearCompactionLocked resets the manual compaction gate. Caller holds
// sess.mu.
func (sess *sessionState) clearCompactionLocked() {
	sess.compacting = false
	sess.compactSeenStart = false
	sess.compactResultSeen = false
	sess.compactResultAt = time.Time{}
}

type runState struct {
	id        string
	sessionID int64
	session   *sessionState
	// agentOrigin marks a prompt submitted through send_to_task so every
	// user-visible message is tagged as AI-originated.
	agentOrigin bool

	// Guarded by session.mu.
	status  string
	text    string
	errText string
	// segments holds one assistant message's text per kernel assistant
	// message. A single run can contain several assistant messages (text,
	// tool call, more text); replacing run.text on every full-text event
	// would keep only the last one.
	segments    []textSegment
	tools       []*toolLine
	started     time.Time
	message     domain.MessageRef
	hasMsg      bool
	dirty       bool
	final       bool
	finalSent   bool
	sawActivity bool
	// autoRetry marks the follow-up turn started after a send_file path
	// failure; it must not trigger another retry if it fails again.
	autoRetry bool

	// Steer state is guarded by session.mu. steerInFlight counts backend calls
	// that have not returned; steerAwaiting counts accepted steers waiting for
	// delivery confirmation. A terminal arriving while either is non-zero is
	// held in deferredTerminal until the kernel acknowledges or the grace
	// timer expires.
	steerInFlight       int
	steerAwaiting       int
	steerEarlyDelivered int
	deferredTerminal    *terminalState
	steerTimer          *time.Timer

	// Cost baseline captured when the run starts; the run cost is the session
	// total minus this baseline.
	costBase      float64
	costBaseKnown bool
	runCost       float64
	runCostKnown  bool

	// flushMu serializes channel updates and makes the final update observe
	// everything written before it.
	flushMu sync.Mutex
	done    chan struct{}
}

type toolLine struct {
	CallID string
	Tool   string
	Input  string
	Output string
	Error  string
	Status string
}

// textSegment is the streamed text of one kernel text block. key combines the
// assistant message ID and the block ID when the event carries them; an empty
// key means the segment was restored from a resync or arrived without an ID.
type textSegment struct {
	key  string
	text string
}

type pendingApproval struct {
	id       string
	run      *runState
	session  *sessionState
	perm     agent.Permission
	message  domain.MessageRef
	hasMsg   bool
	created  time.Time
	resolved bool
}

type pendingForm struct {
	id       string
	run      *runState
	session  *sessionState
	platform domain.Platform
	form     agent.Form
	answers  map[string]map[int]bool
	step     int
	message  domain.MessageRef
	hasMsg   bool
	created  time.Time
	resolved bool
}

func New(cfg config.Config, log *slog.Logger, st *store.Store, ag agent.Agent, channels ...domain.Channel) *Service {
	s := &Service{
		cfg:         cfg,
		log:         log,
		store:       st,
		agent:       ag,
		channels:    make(map[domain.Platform]domain.Channel, len(channels)),
		sessions:    make(map[string]*sessionState),
		byKernel:    make(map[string]*sessionState),
		approvals:   make(map[string]*pendingApproval),
		forms:       make(map[string]*pendingForm),
		unreachable: make(map[int64]struct{}),
		runCtx:      context.Background(),
		steerGrace:  defaultSteerGrace,
	}
	for _, ch := range channels {
		s.channels[ch.Name()] = ch
	}
	return s
}

// Start waits for the kernel, installs provider credentials, and starts the
// event stream plus every configured channel. It returns once the kernel is
// ready; channel failures after that are logged and do not take down the
// process.
func (s *Service) Start(ctx context.Context) error {
	staleRuns, staleKernels, err := s.store.ResetRunningRuns(ctx, s.agent.Name())
	if err != nil {
		s.log.Warn("reset stale runs", "error", err)
	} else if staleRuns > 0 {
		s.log.Info("marked stale runs aborted", "count", staleRuns, "kernel_sessions", len(staleKernels))
	}

	if err := s.waitForKernel(ctx); err != nil {
		return err
	}
	// A run that was live when the previous process died may still be blocked
	// on a form or permission whose owner is gone. Interrupt it before the
	// channels start accepting prompts, otherwise the next message queues
	// behind it and appears stuck at "processing".
	for _, kernelID := range staleKernels {
		abortCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := s.agent.Abort(abortCtx, kernelID)
		cancel()
		if err != nil {
			s.log.Warn("abort stale kernel session failed", "kernel_session", kernelID, "error", err)
			continue
		}
		s.log.Info("aborted stale kernel session", "kernel_session", kernelID)
	}
	if b, ok := s.agent.(agent.Bootstrapper); ok {
		if err := b.Bootstrap(ctx); err != nil {
			return err
		}
	}
	// Model names and context windows are display-only; a failure here must
	// not keep the channels from starting.
	s.loadModels(ctx)

	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.setRunContext(runCtx)
	s.wg.Add(1)
	go s.eventLoop(runCtx)

	for _, ch := range s.channels {
		ch := ch
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.log.Info("channel starting", "platform", ch.Name())
			if err := ch.Run(runCtx, s); err != nil && runCtx.Err() == nil {
				s.log.Error("channel stopped", "platform", ch.Name(), "error", err)
			}
		}()
	}
	if len(s.channels) == 0 {
		s.log.Warn("no IM channels configured; only the HTTP API is active")
	}
	return nil
}

func (s *Service) Wait() { s.wg.Wait() }

func (s *Service) Close() {
	if s.cancel != nil {
		s.cancel()
	}
}

func (s *Service) waitForKernel(ctx context.Context) error {
	deadline := time.Now().Add(s.cfg.Agent.StartupTimeout)
	var last error
	for {
		version, err := s.agent.Health(ctx)
		if err == nil {
			s.log.Info("kernel ready", "backend", s.agent.Name(), "version", version)
			return nil
		}
		last = err
		if time.Now().After(deadline) {
			return &agent.StartupError{Err: last, Deadline: s.cfg.Agent.StartupTimeout}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (s *Service) eventLoop(ctx context.Context) {
	defer s.wg.Done()
	for ev := range s.agent.Stream(ctx) {
		if ev.Type == agent.EventConnected {
			s.log.Info("kernel event stream connected")
			go s.resync(ctx)
			continue
		}
		s.handleAgentEvent(ctx, ev)
	}
}

func (s *Service) handleAgentEvent(ctx context.Context, ev agent.Event) {
	if ev.SessionID == "" {
		return
	}
	s.mu.Lock()
	sess := s.byKernel[ev.SessionID]
	s.mu.Unlock()
	if sess == nil {
		s.log.Debug("event for unknown kernel session", "session", ev.SessionID, "type", ev.Type)
		return
	}
	sess.mu.Lock()
	sess.lastActivityAt = time.Now()
	sess.mu.Unlock()

	// Compaction is an independent kernel execution, so its lifecycle must be
	// handled before the run checks. While a manual compaction is pending
	// there is no run, and its execution idle must not close a later turn.
	if ev.Type == agent.EventCompactionStarted ||
		ev.Type == agent.EventCompactionEnded ||
		ev.Type == agent.EventCompactionFailed {
		s.handleCompactionEvent(ctx, sess, ev)
		return
	}
	if ev.Type == agent.EventIdle && ev.Status == "execution.succeeded" {
		sess.mu.Lock()
		consume := sess.isCompacting() && sess.compactSeenStart
		if consume {
			sess.clearCompactionLocked()
		}
		sess.mu.Unlock()
		if consume {
			return
		}
	}

	// Usage events also matter between runs: the session's cumulative cost is
	// cached so the next run's title starts with the right total.
	if ev.Type == agent.EventUsage {
		sess.mu.Lock()
		sess.applyUsage(ev.Cost, ev.Tokens)
		sess.mu.Unlock()
		return
	}
	if ev.Type == agent.EventMessageDone || ev.Type == agent.EventStepUsage {
		if ev.Tokens.Total() > 0 {
			sess.mu.Lock()
			s.applyTokenUsage(sess, ev)
			sess.mu.Unlock()
		}
	}

	sess.mu.Lock()
	run := sess.run
	if run == nil {
		sess.mu.Unlock()
		return
	}
	switch ev.Type {
	case agent.EventTextDelta, agent.EventText, agent.EventToolCalled,
		agent.EventToolSuccess, agent.EventToolFailed, agent.EventPrompted,
		agent.EventMessageDone, agent.EventStepUsage, agent.EventSteerDelivered:
		run.sawActivity = true
		run.clearDeferredTerminalLocked()
	}
	if ev.Type == agent.EventSteerDelivered {
		switch {
		case run.steerAwaiting > 0:
			run.steerAwaiting--
		case run.steerInFlight > 0 && run.steerEarlyDelivered < run.steerInFlight:
			// The kernel can acknowledge a steer before the backend call
			// returns. Remember it so attemptSteer does not arm a phantom
			// wait after the call succeeds.
			run.steerEarlyDelivered++
		}
	}
	switch ev.Type {
	case agent.EventTextDelta:
		run.appendText(textEventKey(ev), ev.Delta)
		run.dirty = true
	case agent.EventText:
		if ev.Text != "" {
			run.setMessageText(textEventKey(ev), ev.Text)
			run.dirty = true
		}
	case agent.EventToolCalled:
		line := findTool(run, ev.ToolCallID)
		if line == nil {
			line = &toolLine{CallID: ev.ToolCallID, Tool: ev.Tool, Status: "running"}
			run.tools = append(run.tools, line)
		}
		if ev.Tool != "" {
			line.Tool = ev.Tool
		}
		line.Input = truncate(ev.Text, 600)
		run.dirty = true
	case agent.EventToolSuccess:
		line := findTool(run, ev.ToolCallID)
		if line == nil {
			line = &toolLine{CallID: ev.ToolCallID, Tool: "tool"}
			run.tools = append(run.tools, line)
		}
		line.Status = "done"
		line.Output = truncate(ev.Text, 800)
		run.dirty = true
	case agent.EventToolFailed:
		line := findTool(run, ev.ToolCallID)
		if line == nil {
			line = &toolLine{CallID: ev.ToolCallID, Tool: "tool"}
			run.tools = append(run.tools, line)
		}
		line.Status = "failed"
		line.Error = truncate(firstNonEmpty(ev.Error, ev.Text), 800)
		run.dirty = true
	case agent.EventPermission:
		if ev.Permission != nil {
			sess.mu.Unlock()
			s.requestApproval(ctx, sess, run, *ev.Permission)
			return
		}
	case agent.EventIdle:
		if !run.sawActivity && time.Since(run.started) < 2*time.Second {
			// A late idle event from the previous turn can arrive just after a
			// new prompt was accepted. Do not let it close the new run.
			break
		}
		sess.mu.Unlock()
		s.deferOrFinish(ctx, sess, run, "done", "")
		return
	case agent.EventStatus:
		if ev.Status == "busy" {
			run.sawActivity = true
			break
		}
		if ev.Status == "idle" {
			if !run.sawActivity && time.Since(run.started) < 2*time.Second {
				break
			}
			sess.mu.Unlock()
			s.deferOrFinish(ctx, sess, run, "done", "")
			return
		}
	case agent.EventMessageDone:
		// message.updated is only a completion hint; session.idle remains the
		// authoritative end of a turn. Do not finish here, otherwise tool calls
		// after the first assistant message would be cut off.
	case agent.EventRunError, agent.EventStepFailed:
		sess.mu.Unlock()
		s.deferOrFinish(ctx, sess, run, "error", truncate(ev.Error, 1200))
		return
	case agent.EventInterrupted:
		sess.mu.Unlock()
		s.deferOrFinish(ctx, sess, run, "aborted", "执行已中断")
		return
	case agent.EventQuestion:
		sess.mu.Unlock()
		if ev.Form != nil {
			s.requestForm(ctx, sess, run, *ev.Form)
			return
		}
		s.handleQuestion(ctx, sess, run, ev)
		return
	}
	sess.mu.Unlock()
}

// handleCompactionEvent reports a manual compaction's result. The prompt gate
// stays closed until the compaction execution's idle arrives (or the grace
// timer expires), so a queued message cannot be mistaken for that execution's
// turn.
func (s *Service) handleCompactionEvent(ctx context.Context, sess *sessionState, ev agent.Event) {
	sess.mu.Lock()
	if ev.Type == agent.EventCompactionStarted {
		if sess.compacting {
			sess.compactSeenStart = true
		}
		sess.mu.Unlock()
		return
	}
	if !sess.compacting || sess.compactResultSeen {
		sess.mu.Unlock()
		return
	}
	sess.compactResultSeen = true
	sess.compactResultAt = time.Now()
	row := sess.row
	sess.mu.Unlock()

	text := "✅ 上下文压缩完成。"
	if ev.Type == agent.EventCompactionFailed {
		s.log.Warn("context compaction failed", "kernel_session", ev.SessionID, "error", ev.Error)
		lower := strings.ToLower(ev.Error)
		switch {
		case strings.Contains(lower, "nothing to compact"), strings.Contains(lower, "not enough messages"):
			text = "当前上下文还很短，不需要压缩。"
		case strings.TrimSpace(ev.Error) != "":
			text = "❌ 上下文压缩失败: " + truncate(ev.Error, 300)
		default:
			text = "❌ 上下文压缩失败。"
		}
	} else {
		s.log.Info("context compaction finished", "kernel_session", ev.SessionID)
	}

	ch := s.channels[domain.Platform(row.Platform)]
	if ch == nil {
		return
	}
	_, err := ch.Send(ctx, domain.ChatRef{
		Platform: domain.Platform(row.Platform),
		ChatID:   row.ChatID,
		ThreadID: row.ThreadID,
	}, domain.Outbound{Text: text, Markdown: true})
	if err != nil {
		s.log.Warn("send compaction result failed", "platform", row.Platform, "error", err)
	}
}

func findTool(run *runState, callID string) *toolLine {
	for i := len(run.tools) - 1; i >= 0; i-- {
		if callID != "" && run.tools[i].CallID == callID {
			return run.tools[i]
		}
	}
	if callID == "" && len(run.tools) > 0 {
		return run.tools[len(run.tools)-1]
	}
	return nil
}

// textEventKey identifies one text block. OpenCode 2.x emits several text
// blocks per assistant message (ordinal), and one run contains several
// assistant messages; both dimensions must be part of the key or the last
// block overwrites everything before it.
func textEventKey(ev agent.Event) string {
	if ev.AssistantMessageID != "" {
		if ev.TextID != "" {
			return ev.AssistantMessageID + "|" + ev.TextID
		}
		return ev.AssistantMessageID
	}
	if ev.MessageID != "" {
		if ev.TextID != "" {
			return ev.MessageID + "|" + ev.TextID
		}
		return ev.MessageID
	}
	return ev.TextID
}

// appendText adds a streaming delta to the assistant message it belongs to.
// Events without a message ID (legacy parts) continue the current segment.
func (run *runState) appendText(key, delta string) {
	if delta == "" {
		return
	}
	if key == "" {
		if len(run.segments) == 0 {
			run.segments = append(run.segments, textSegment{})
		}
		run.segments[len(run.segments)-1].text += delta
		run.rebuildText()
		return
	}
	for i := range run.segments {
		if run.segments[i].key == key {
			run.segments[i].text += delta
			run.rebuildText()
			return
		}
	}
	run.segments = append(run.segments, textSegment{key: key, text: delta})
	run.rebuildText()
}

// setMessageText replaces the segment for one assistant message. The kernel's
// text-ended event carries the complete text of that message, not of the whole
// run, so earlier assistant messages must survive.
func (run *runState) setMessageText(key, text string) {
	if text == "" {
		return
	}
	if key == "" {
		if len(run.segments) == 0 {
			run.segments = append(run.segments, textSegment{text: text})
		} else {
			run.segments[len(run.segments)-1].text = text
		}
		run.rebuildText()
		return
	}
	for i := range run.segments {
		if run.segments[i].key == key {
			run.segments[i].text = text
			run.rebuildText()
			return
		}
	}
	run.segments = append(run.segments, textSegment{key: key, text: text})
	run.rebuildText()
}

// rebuildText joins the non-empty assistant messages in arrival order.
func (run *runState) rebuildText() {
	parts := make([]string, 0, len(run.segments))
	for _, seg := range run.segments {
		if text := strings.TrimSpace(seg.text); text != "" {
			parts = append(parts, text)
		}
	}
	run.text = strings.Join(parts, "\n\n")
}

func (s *Service) resync(ctx context.Context) {
	s.mu.Lock()
	states := make([]*sessionState, 0, len(s.sessions))
	for _, st := range s.sessions {
		states = append(states, st)
	}
	s.mu.Unlock()

	for _, sess := range states {
		sess.mu.Lock()
		run := sess.run
		kernelID := sess.row.KernelSessionID
		sess.mu.Unlock()
		if run == nil || kernelID == "" {
			continue
		}
		msgs, err := s.agent.Messages(ctx, kernelID)
		if err != nil {
			s.log.Debug("resync messages failed", "session", kernelID, "error", err)
			continue
		}
		// The current turn starts after the latest user message. Only assistant
		// messages from that point belong to this run; earlier turns are history.
		start := 0
		for i, m := range msgs {
			if m.Role == "user" {
				start = i + 1
			}
		}
		var parts []string
		for _, m := range msgs[start:] {
			if m.Role == "assistant" && strings.TrimSpace(m.Text) != "" {
				parts = append(parts, strings.TrimSpace(m.Text))
			}
		}
		text := strings.Join(parts, "\n\n")
		if text == "" {
			continue
		}
		sess.mu.Lock()
		if sess.run == run && len(text) > len(run.text) {
			segments := make([]textSegment, 0, len(parts))
			for _, part := range parts {
				segments = append(segments, textSegment{text: part})
			}
			run.segments = segments
			run.rebuildText()
			run.dirty = true
		}
		sess.mu.Unlock()
	}
}

func (s *Service) Handle(ctx context.Context, in domain.Inbound) error {
	if in.EventID != "" {
		fresh, err := s.store.MarkEventProcessed(ctx, string(in.Platform), in.EventID)
		if err != nil {
			s.log.Warn("dedupe failed", "error", err, "event", in.EventID)
		} else if !fresh {
			return nil
		}
	}
	if !s.allowed(in.Platform, in.UserID) {
		s.sendUnauthorized(ctx, in)
		return nil
	}
	if in.Kind == domain.InboundApproval {
		if in.Approval == nil {
			return nil
		}
		return s.handleApproval(ctx, in)
	}
	if in.Kind == domain.InboundForm {
		if in.Form == nil {
			return nil
		}
		return s.handleFormChoice(ctx, in)
	}
	text := strings.TrimSpace(in.Text)
	if text == "" && len(in.Files) == 0 {
		return nil
	}
	if strings.HasPrefix(text, "/") && len(in.Files) == 0 {
		return s.handleCommand(ctx, in, text)
	}
	return s.handlePrompt(ctx, in, text)
}

func (s *Service) allowed(platform domain.Platform, userID string) bool {
	switch platform {
	case domain.PlatformFeishu:
		for _, id := range s.cfg.Feishu.AllowedOpenIDs {
			if id == userID {
				return true
			}
		}
	case domain.PlatformTelegram:
		uid, err := strconv.ParseInt(userID, 10, 64)
		if err != nil {
			return false
		}
		for _, id := range s.cfg.Telegram.AllowedUserIDs {
			if id == uid {
				return true
			}
		}
	}
	return false
}

func (s *Service) sendUnauthorized(ctx context.Context, in domain.Inbound) {
	ch := s.channels[in.Platform]
	if ch == nil {
		return
	}
	text := fmt.Sprintf("你的 %s 用户 ID 是 `%s`。请将其加入白名单后重启 workbench。", in.Platform, in.UserID)
	_, err := ch.Send(ctx, domain.ChatRef{Platform: in.Platform, ChatID: in.ChatID, ThreadID: in.ThreadID}, domain.Outbound{
		Title:    "🔒 未授权",
		Tone:     domain.ToneWarning,
		Text:     text,
		Markdown: true,
	})
	if err != nil {
		s.log.Warn("send unauthorized notice failed", "platform", in.Platform, "error", err)
	}
}

func (s *Service) channel(platform domain.Platform) (domain.Channel, error) {
	ch := s.channels[platform]
	if ch == nil {
		return nil, fmt.Errorf("channel %s is not configured", platform)
	}
	return ch, nil
}

func (s *Service) sessionFor(ctx context.Context, in domain.Inbound) (*sessionState, error) {
	key := sessionKey(in)
	s.mu.Lock()
	if st := s.sessions[key]; st != nil {
		s.mu.Unlock()
		return st, nil
	}
	s.mu.Unlock()

	row, err := s.store.GetOrCreateSession(ctx, string(in.Platform), in.UserID, in.ChatID, in.ThreadID, s.cfg.Workbench.Workdir)
	if err != nil {
		return nil, err
	}
	if err := s.syncBackend(ctx, &row); err != nil {
		return nil, err
	}
	st := &sessionState{row: row}
	s.mu.Lock()
	if existing := s.sessions[key]; existing != nil {
		s.mu.Unlock()
		return existing, nil
	}
	s.sessions[key] = st
	if row.KernelSessionID != "" {
		s.byKernel[row.KernelSessionID] = st
	}
	s.mu.Unlock()
	return st, nil
}

// syncBackend resets the stored kernel session when WORKBENCH_AGENT changed.
// Kernel session IDs are opaque to the other backend, so continuing with the
// old ID would make every prompt fail; the IM conversation mapping and workdir
// are kept, only the agent context starts fresh.
func (s *Service) syncBackend(ctx context.Context, row *store.Session) error {
	backend := s.agent.Name()
	if row.Backend == backend {
		return nil
	}
	oldKernel := row.KernelSessionID
	if oldKernel != "" {
		if err := s.store.SetKernelSession(ctx, row.ID, ""); err != nil {
			return fmt.Errorf("reset kernel session: %w", err)
		}
	}
	if err := s.store.SetSessionBackend(ctx, row.ID, backend); err != nil {
		return fmt.Errorf("save session backend: %w", err)
	}
	row.KernelSessionID = ""
	row.Backend = backend
	if oldKernel != "" {
		s.log.Info("agent backend changed; kernel session reset", "session", row.ID, "backend", backend)
	}
	return nil
}

func sessionKey(in domain.Inbound) string {
	return strings.Join([]string{string(in.Platform), in.UserID, in.ChatID, in.ThreadID}, "|")
}

func (s *Service) setKernel(ctx context.Context, sess *sessionState, kernelID string) error {
	sess.mu.Lock()
	old := sess.row.KernelSessionID
	id := sess.row.ID
	if old != kernelID {
		// Cost and context belong to the previous kernel session.
		sess.resetUsageLocked()
	}
	sess.row.KernelSessionID = kernelID
	sess.mu.Unlock()

	s.mu.Lock()
	if old != "" {
		delete(s.byKernel, old)
	}
	if kernelID != "" {
		s.byKernel[kernelID] = sess
	}
	s.mu.Unlock()
	return s.store.SetKernelSession(ctx, id, kernelID)
}

func (s *Service) clearKernel(ctx context.Context, sess *sessionState) error {
	return s.setKernel(ctx, sess, "")
}

func (s *Service) send(ctx context.Context, in domain.Inbound, text string) {
	ch := s.channels[in.Platform]
	if ch == nil {
		return
	}
	if _, err := ch.Send(ctx, domain.ChatRef{Platform: in.Platform, ChatID: in.ChatID, ThreadID: in.ThreadID},
		domain.Outbound{Text: text, Markdown: true}); err != nil {
		s.log.Warn("send failed", "platform", in.Platform, "error", err)
	}
}

func (s *Service) update(ctx context.Context, ref domain.MessageRef, msg domain.Outbound) error {
	ch := s.channels[ref.Platform]
	if ch == nil {
		err := fmt.Errorf("channel %s is not configured", ref.Platform)
		s.log.Warn("update failed", "platform", ref.Platform, "message", ref.MessageID, "error", err)
		return err
	}
	if err := ch.Update(ctx, ref, msg); err != nil {
		s.log.Warn("update failed", "platform", ref.Platform, "message", ref.MessageID, "error", err)
		return err
	}
	return nil
}

func (s *Service) logRun(run *runState, msg string, args ...any) {
	args = append([]any{"run", run.id, "session", run.sessionID}, args...)
	s.log.Info(msg, args...)
}

func truncate(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	// Avoid splitting a UTF-8 rune.
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
