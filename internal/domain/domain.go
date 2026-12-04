package domain

import "context"

// Platform identifies the IM transport. New transports implement Channel and
// register themselves with the service; nothing in the service depends on a
// concrete SDK.
type Platform string

const (
	PlatformFeishu   Platform = "feishu"
	PlatformTelegram Platform = "telegram"
)

// ChatRef is the addressable conversation. ThreadID is empty for transports
// without topics.
type ChatRef struct {
	Platform Platform
	ChatID   string
	ThreadID string
}

func (c ChatRef) String() string {
	if c.ThreadID == "" {
		return string(c.Platform) + ":" + c.ChatID
	}
	return string(c.Platform) + ":" + c.ChatID + ":" + c.ThreadID
}

// MessageRef is a sent message that can be edited in place.
type MessageRef struct {
	ChatRef
	MessageID string
}

type InboundKind int

const (
	InboundMessage InboundKind = iota
	InboundApproval
)

// Inbound is the normalized result of a platform event. Every channel funnels
// both chat messages and button callbacks through this type.
type Inbound struct {
	Kind      InboundKind
	Platform  Platform
	EventID   string
	UserID    string
	ChatID    string
	ThreadID  string
	MessageID string
	Text      string
	Approval  *ApprovalDecision
}

type Decision string

const (
	DecisionOnce   Decision = "once"
	DecisionAlways Decision = "always"
	DecisionReject Decision = "reject"
)

type ApprovalDecision struct {
	ApprovalID string
	Decision   Decision
}

// ApprovalPrompt is transport-neutral. Feishu renders it as a card with
// callback buttons; Telegram renders it as an inline keyboard.
type ApprovalPrompt struct {
	ID      string
	Tool    string
	Summary string
}

// Outbound is what a channel sends. Markdown means "render as rich text if the
// transport supports it"; channels may fall back to plain text.
type Outbound struct {
	Text     string
	Markdown bool
	Approval *ApprovalPrompt
	Final    bool
	// ClearKeyboard asks Telegram to remove an inline keyboard that belonged
	// to a resolved approval. Other transports ignore it.
	ClearKeyboard bool
}

// Handler receives normalized inbound events. Implementations must be safe to
// call from multiple channel goroutines.
type Handler interface {
	Handle(ctx context.Context, in Inbound) error
}

// Channel is the only surface a transport needs to implement.
type Channel interface {
	Name() Platform
	Run(ctx context.Context, handler Handler) error
	Send(ctx context.Context, chat ChatRef, msg Outbound) (MessageRef, error)
	Update(ctx context.Context, ref MessageRef, msg Outbound) error
}
