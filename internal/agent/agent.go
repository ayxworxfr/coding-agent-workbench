package agent

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"
)

// ErrFormUnsupported is returned when the kernel generation cannot reply to
// interactive forms. The service falls back to cancelling the form.
var ErrFormUnsupported = errors.New("kernel does not support form replies")

// ErrUsageUnsupported is returned when the kernel generation cannot report
// session cost or token usage. The service then omits the affected stats
// instead of showing a wrong baseline.
var ErrUsageUnsupported = errors.New("kernel does not expose session usage")

// ErrCompactUnsupported is returned when the kernel generation cannot
// summarize a session in place. The service then points the user at /new.
var ErrCompactUnsupported = errors.New("kernel does not support context compaction")

// ErrNotFound marks a request for a kernel resource that is already gone.
// Adapters wrap it (for example on HTTP 404) so the service can tell an
// expired approval or form apart from a transport failure without importing
// the adapter package.
var ErrNotFound = errors.New("kernel resource not found")

// ErrSteerUnsupported is returned when the kernel backend has no active-turn
// steering support (for example the OpenCode 1.x API).
var ErrSteerUnsupported = errors.New("kernel does not support steering")

// ErrNoActiveTurn is returned when steering is requested but the kernel has no
// active turn to receive it. The service falls back to queueing the message.
var ErrNoActiveTurn = errors.New("kernel has no active turn to steer")

// IsNotFound reports whether err means the addressed kernel resource no
// longer exists.
func IsNotFound(err error) bool { return errors.Is(err, ErrNotFound) }

// TokenUsage mirrors the kernel's token counters for one assistant message or
// a whole session.
type TokenUsage struct {
	Input     int64      `json:"input"`
	Output    int64      `json:"output"`
	Reasoning int64      `json:"reasoning"`
	Cache     CacheUsage `json:"cache"`
}

type CacheUsage struct {
	Read  int64 `json:"read"`
	Write int64 `json:"write"`
}

// Total is the number of tokens the kernel counts against the context window.
// It matches OpenCode's own context usage calculation.
func (t TokenUsage) Total() int64 {
	return t.Input + t.Output + t.Reasoning + t.Cache.Read + t.Cache.Write
}

// CacheRate is the share of prompt tokens served from the cache, in percent.
// The denominator matches OpenCode's cost panel (input + cache only).
func (t TokenUsage) CacheRate() (int, bool) {
	denom := t.Input + t.Cache.Read + t.Cache.Write
	if denom <= 0 {
		return 0, false
	}
	return int(math.Round(float64(t.Cache.Read) / float64(denom) * 100)), true
}

// ModelRef identifies the model that produced a message.
type ModelRef struct {
	ProviderID string `json:"providerID"`
	ID         string `json:"id"`
}

func (m ModelRef) Empty() bool { return m.ID == "" && m.ProviderID == "" }

// SessionUsage is the kernel's cumulative usage for one session.
type SessionUsage struct {
	Cost   float64
	Tokens TokenUsage
	Model  ModelRef
}

// Event is a normalized kernel event. Adapters collapse their transport
// payloads (OpenCode's SSE events, Claude Code's stream-json lines) into these
// fields, so the service never parses transport payloads.
type Event struct {
	ID                 string
	Type               string
	SessionID          string
	MessageID          string
	AssistantMessageID string
	// TextID identifies one text block inside an assistant message. A single
	// message can contain several text blocks around tool calls; the kernel
	// numbers them (OpenCode 2.x "ordinal") or assigns an ID (1.x "textID").
	TextID     string
	ToolCallID string
	Tool       string
	Delta      string
	Text       string
	Status     string
	Error      string
	Cost       float64
	Tokens     TokenUsage
	Model      ModelRef
	// ContextLimit is the model's context window when the kernel reports it
	// with a step-usage event; the service uses it if the model catalog has no
	// entry for the model.
	ContextLimit int64
	Permission   *Permission
	Form         *Form
	Raw          json.RawMessage
}

const (
	EventConnected = "stream.connected"
	EventError     = "stream.error"
)

// Permission is an approval request from the kernel.
type Permission struct {
	ID        string
	SessionID string
	CallID    string
	Tool      string
	Action    string
	Summary   string
	Patterns  []string
	V2        bool
}

// Form is an interactive form created by the kernel. Option fields (string,
// multiselect and boolean) are rendered by the workbench; the remaining field
// kinds are carried so the service can reject the form instead of showing an
// unanswerable prompt.
type Form struct {
	ID        string
	SessionID string
	Title     string
	// CallID is the kernel tool call that owns the form, when the kernel
	// exposes one (Claude Code's AskUserQuestion uses its tool_use_id). The
	// service uses it to update the in-flight tool row instead of adding a
	// second one; kernels without a tool call leave it empty.
	CallID string
	Fields []FormField
}

type FormField struct {
	Key         string
	Title       string
	Description string
	Type        string
	Required    bool
	Custom      bool
	Conditional bool
	Hidden      bool
	MinItems    int
	MaxItems    int
	Options     []FormOption
}

type FormOption struct {
	Value string
	Label string
}

type Session struct {
	ID        string
	Title     string
	Directory string
	// TaskID is the workbench task (sessions.id) that owns this kernel
	// session; adapters pass it to MCP tools so a task can identify itself.
	TaskID string
}

type Model struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// ContextLimit is the model's context window in tokens; zero means the
	// kernel did not report one.
	ContextLimit int64 `json:"contextLimit,omitempty"`
	// Free is true when the kernel reports a pricing table whose input,
	// output and cache prices are all zero.
	Free bool `json:"free,omitempty"`
}

type Provider struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Models []Model `json:"models"`
}

type Message struct {
	Role string
	Text string
}

// Agent is the execution kernel. OpenCode and Claude Code are the concrete
// adapters; keeping this interface transport-neutral lets a second kernel be a
// new package rather than a service rewrite.
type Agent interface {
	// Name identifies the adapter for logs, status output and the backend
	// recorded on each session ("opencode", "claudecode").
	Name() string
	Health(ctx context.Context) (version string, err error)
	CreateSession(ctx context.Context, title, directory string) (Session, error)
	// Prompt starts one turn. Kernels that run a local process use
	// Session.Directory as the working directory; hosted kernels ignore it.
	Prompt(ctx context.Context, session Session, text string) error
	Abort(ctx context.Context, sessionID string) error
	ResolvePermission(ctx context.Context, permission Permission, decision string) error
	// ReplyForm answers an interactive form with field key -> option value.
	ReplyForm(ctx context.Context, sessionID, formID string, answer map[string]any) error
	// CancelForm dismisses a form that the workbench cannot or will not render.
	CancelForm(ctx context.Context, sessionID, formID string) error
	// PendingForms lists forms the kernel is still waiting on. The service
	// uses it to clear prompts orphaned by a previous process.
	PendingForms(ctx context.Context, sessionID string) ([]Form, error)
	// SessionInfo reports the session's cumulative cost and tokens. The
	// service uses it as a per-run cost baseline and to restore stats after a
	// restart. Kernels that cannot report usage return ErrUsageUnsupported.
	SessionInfo(ctx context.Context, sessionID string) (SessionUsage, error)
	// Compact queues a summary of the session's history. The kernel runs it
	// asynchronously and reports progress through compaction events; kernels
	// without compaction return ErrCompactUnsupported.
	Compact(ctx context.Context, sessionID string) error
	Messages(ctx context.Context, sessionID string) ([]Message, error)
	ListProviders(ctx context.Context) ([]Provider, error)
	Stream(ctx context.Context) <-chan Event
}

// Bootstrapper is an optional interface for kernels that need a one-time setup
// step after Health succeeds, such as installing provider credentials through
// the kernel's own API. The service calls it once during Start; adapters that
// need nothing simply do not implement it.
type Bootstrapper interface {
	Bootstrap(ctx context.Context) error
}

// Steerer is an optional interface for kernels that can inject a message into
// the active turn. Steer only applies while a turn is running; callers handle
// ErrNoActiveTurn, ErrSteerUnsupported and other errors by falling back to the
// normal prompt queue.
type Steerer interface {
	Steer(ctx context.Context, session Session, text string) error
}

type StartupError struct {
	Err      error
	Deadline time.Duration
}

func (e *StartupError) Error() string {
	return "agent did not become ready within " + e.Deadline.String() + ": " + e.Err.Error()
}

func (e *StartupError) Unwrap() error { return e.Err }
