package domain

import (
	"context"
	"io"
)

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
	InboundForm
)

// InboundFile is a file attached to an inbound chat message. Channels defer
// downloading until the service has authorized the sender and checked limits,
// so Open may be called at most once. Size is the sender-reported size, or 0
// when the platform does not provide one.
type InboundFile struct {
	Name string
	MIME string
	Size int64
	Open func(ctx context.Context) (io.ReadCloser, error)
}

// Inbound is the normalized result of a platform event. Every channel funnels
// chat messages and button callbacks through this type.
type Inbound struct {
	Kind      InboundKind
	Platform  Platform
	EventID   string
	UserID    string
	ChatID    string
	ThreadID  string
	MessageID string
	Text      string
	Files     []InboundFile
	Approval  *ApprovalDecision
	Form      *FormChoice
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

// FormAction is the kind of interaction a form callback represents.
type FormAction string

const (
	FormChoose FormAction = "choose"
	FormSubmit FormAction = "submit"
	FormCancel FormAction = "cancel"
)

// FormChoice is a platform-neutral form callback. FieldIndex and OptionIndex
// address the pending prompt; channels never send option values back.
type FormChoice struct {
	FormID      string
	FieldIndex  int
	OptionIndex int
	Action      FormAction
}

// ApprovalPrompt is transport-neutral. Feishu renders it as a card with
// callback buttons; Telegram renders it as an inline keyboard.
type ApprovalPrompt struct {
	ID      string
	Tool    string
	Summary string
}

// FormPrompt is a transport-neutral interactive form. Channels render the
// fields as buttons; SubmitAllowed asks for a submit action when the form
// cannot settle on a single click (multiple fields, or a multiselect field).
type FormPrompt struct {
	ID            string
	Fields        []FormFieldView
	SubmitAllowed bool
	// SubmitLabel is "提交" for a whole form, or "下一题" when a Telegram
	// form is asked one field at a time. Channels fall back to "提交".
	SubmitLabel string
}

type FormFieldView struct {
	// Index is the field's position in the full kernel form. Channels put it
	// in callback data because a sequential channel may display only one field
	// while the service still needs the original index.
	Index       int
	Title       string
	Description string
	Required    bool
	Multiple    bool
	Options     []FormOptionView
}

type FormOptionView struct {
	Label    string
	Selected bool
}

// Tone is the visual intent of a message. Channels map it to a card header
// color or ignore it.
type Tone string

const (
	ToneDefault Tone = ""
	ToneRunning Tone = "running"
	ToneSuccess Tone = "success"
	ToneWarning Tone = "warning"
	ToneError   Tone = "error"
	ToneMuted   Tone = "muted"
)

// ToolStatus is the render state of one tool call.
type ToolStatus string

const (
	ToolRunning ToolStatus = "running"
	ToolDone    ToolStatus = "done"
	ToolFailed  ToolStatus = "failed"
	ToolWaiting ToolStatus = "waiting"
	ToolDenied  ToolStatus = "denied"
)

// ToolView is a compact, transport-neutral description of a tool call. The
// service decides what is worth showing; channels decide how to lay it out.
type ToolView struct {
	Label   string
	Summary string
	Detail  string
	Status  ToolStatus
}

// FileAttachment is a file the workbench sends to a chat. Channels upload Data
// as a file (or an image when appropriate); the service enforces the size cap
// before constructing an attachment.
type FileAttachment struct {
	Name string
	MIME string
	Data []byte
}

// Outbound is what a channel sends. Text is the assistant's markdown body;
// Title, Tools, Footer and Approval are optional structured sections so each
// transport can lay them out without parsing one concatenated string. Files
// are delivered as separate uploads after any text content.
type Outbound struct {
	Title     string
	Tone      Tone
	Text      string
	Tools     []ToolView
	ToolCount int
	Footer    string
	Approval  *ApprovalPrompt
	Form      *FormPrompt
	Files     []FileAttachment
	Final     bool
	// ClearKeyboard asks Telegram to remove an inline keyboard that belonged
	// to a resolved approval. Other transports ignore it.
	ClearKeyboard bool
	Markdown      bool
}

// HasTextContent reports whether the outbound message has anything to render
// besides file attachments.
func (o Outbound) HasTextContent() bool {
	return o.Title != "" || o.Text != "" || len(o.Tools) > 0 || o.Footer != "" ||
		o.Approval != nil || o.Form != nil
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
