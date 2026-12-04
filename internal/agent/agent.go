package agent

import (
	"context"
	"encoding/json"
	"time"
)

// Event is a normalized kernel event. The OpenCode adapter is responsible for
// collapsing the different event generations (message.part.* and
// session.next.*) into these fields, so the service never parses transport
// payloads.
type Event struct {
	ID                 string
	Type               string
	SessionID          string
	MessageID          string
	AssistantMessageID string
	ToolCallID         string
	Tool               string
	Delta              string
	Text               string
	Status             string
	Error              string
	Permission         *Permission
	Raw                json.RawMessage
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

type Session struct {
	ID        string
	Title     string
	Directory string
}

type Model struct {
	ID   string `json:"id"`
	Name string `json:"name"`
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

// Agent is the execution kernel. OpenCode is the only implementation today;
// keeping this interface small makes a second kernel a new package rather than
// a service rewrite.
type Agent interface {
	Health(ctx context.Context) (version string, err error)
	CreateSession(ctx context.Context, title, directory string) (Session, error)
	Prompt(ctx context.Context, sessionID, text string) error
	Abort(ctx context.Context, sessionID string) error
	ResolvePermission(ctx context.Context, permission Permission, decision string) error
	// CancelForm dismisses an interactive question/form. The workbench has no
	// form UI yet; cancelling is preferable to blocking the kernel forever.
	CancelForm(ctx context.Context, sessionID, formID string) error
	Messages(ctx context.Context, sessionID string) ([]Message, error)
	ListProviders(ctx context.Context) ([]Provider, error)
	SetAuth(ctx context.Context, providerID, apiKey string) error
	Stream(ctx context.Context) <-chan Event
}

type StartupError struct {
	Err      error
	Deadline time.Duration
}

func (e *StartupError) Error() string {
	return "agent did not become ready within " + e.Deadline.String() + ": " + e.Err.Error()
}

func (e *StartupError) Unwrap() error { return e.Err }
