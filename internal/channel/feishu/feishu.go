package feishu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	larkws "github.com/larksuite/oapi-sdk-go/v3/ws"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

type Bot struct {
	appID          string
	appSecret      string
	requireMention bool
	api            *lark.Client
	log            *slog.Logger
}

// cardCallbackState collects the card update produced while handling one
// card.action.trigger callback. Feishu must receive the new card in the
// callback response itself: a PATCH issued before that response is sent
// races the client's re-render of the original card and the card snaps back
// to its previous state.
type cardCallbackState struct {
	messageID string

	mu   sync.Mutex
	card json.RawMessage
}

type cardCallbackKey struct{}

func (s *cardCallbackState) capture(messageID, content string) bool {
	if s == nil || s.messageID == "" || s.messageID != messageID {
		return false
	}
	s.mu.Lock()
	s.card = json.RawMessage(content)
	s.mu.Unlock()
	return true
}

func (s *cardCallbackState) updatedCard() *callback.Card {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.card) == 0 {
		return nil
	}
	return &callback.Card{Type: "raw", Data: s.card}
}

func New(appID, appSecret string, requireMention bool, log *slog.Logger) (*Bot, error) {
	if appID == "" || appSecret == "" {
		return nil, errors.New("feishu app id/secret is empty")
	}
	if log == nil {
		log = slog.Default()
	}
	api := lark.NewClient(appID, appSecret, lark.WithLogLevel(larkcore.LogLevelWarn))
	return &Bot{appID: appID, appSecret: appSecret, requireMention: requireMention, api: api, log: log}, nil
}

func (b *Bot) Name() domain.Platform { return domain.PlatformFeishu }

func (b *Bot) Run(ctx context.Context, handler domain.Handler) error {
	dispatcher := dispatcher.NewEventDispatcher("", "")
	dispatcher.OnP2MessageReceiveV1(func(ctx context.Context, event *larkim.P2MessageReceiveV1) error {
		return b.onMessage(ctx, handler, event)
	})
	dispatcher.OnP2CardActionTrigger(func(ctx context.Context, event *callback.CardActionTriggerEvent) (*callback.CardActionTriggerResponse, error) {
		return b.onCardAction(ctx, handler, event)
	})

	ws := larkws.NewClient(b.appID, b.appSecret,
		larkws.WithEventHandler(dispatcher),
		larkws.WithLogLevel(larkcore.LogLevelInfo),
		larkws.WithOnReady(func() { b.log.Info("feishu websocket ready") }),
		larkws.WithOnReconnecting(func() { b.log.Warn("feishu websocket reconnecting") }),
		larkws.WithOnError(func(err error) { b.log.Warn("feishu websocket error", "error", err) }),
	)
	b.log.Info("feishu long connection starting")
	return ws.Start(ctx)
}

var mentionPattern = regexp.MustCompile(`@_user_\d+`)

func (b *Bot) onMessage(ctx context.Context, handler domain.Handler, event *larkim.P2MessageReceiveV1) error {
	if event == nil || event.Event == nil || event.Event.Message == nil || event.Event.Sender == nil {
		return nil
	}
	msg := event.Event.Message
	if msg.MessageType == nil {
		return nil
	}
	if event.Event.Sender.SenderType != nil && *event.Event.Sender.SenderType == "bot" {
		return nil
	}
	if b.requireMention && msg.ChatType != nil && *msg.ChatType == "group" && len(msg.Mentions) == 0 {
		return nil
	}
	openID := ""
	if event.Event.Sender.SenderId != nil && event.Event.Sender.SenderId.OpenId != nil {
		openID = *event.Event.Sender.SenderId.OpenId
	}
	if openID == "" {
		return nil
	}
	text, files, ok := b.extractMessage(msg)
	if !ok {
		return nil
	}
	if len(files) == 0 {
		files = b.quotedFiles(ctx, msg)
	}
	text = strings.TrimSpace(mentionPattern.ReplaceAllString(text, ""))
	if text == "" && len(files) == 0 {
		return nil
	}
	in := domain.Inbound{
		Kind:     domain.InboundMessage,
		Platform: domain.PlatformFeishu,
		UserID:   openID,
		Text:     text,
		Files:    files,
	}
	if event.EventV2Base != nil && event.EventV2Base.Header != nil {
		in.EventID = "msg:" + event.EventV2Base.Header.EventID
	}
	if msg.ChatId != nil {
		in.ChatID = *msg.ChatId
	}
	if msg.ThreadId != nil {
		in.ThreadID = *msg.ThreadId
	}
	if msg.MessageId != nil {
		in.MessageID = *msg.MessageId
	}
	return handler.Handle(ctx, in)
}

func (b *Bot) onCardAction(ctx context.Context, handler domain.Handler, event *callback.CardActionTriggerEvent) (*callback.CardActionTriggerResponse, error) {
	if event == nil || event.Event == nil || event.Event.Action == nil || event.Event.Operator == nil {
		return toast("无效操作", "error"), nil
	}
	value := event.Event.Action.Value
	in := domain.Inbound{
		Platform: domain.PlatformFeishu,
		UserID:   event.Event.Operator.OpenID,
	}
	toastText := "已处理"
	if formID, _ := value["f"].(string); formID != "" {
		action := domain.FormChoose
		if raw, _ := value["act"].(string); raw != "" {
			action = domain.FormAction(raw)
		}
		switch action {
		case domain.FormSubmit:
			toastText = "已提交"
		case domain.FormCancel:
			toastText = "已取消"
		default:
			toastText = "已选择"
		}
		in.Kind = domain.InboundForm
		in.Form = &domain.FormChoice{
			FormID:      formID,
			FieldIndex:  intValue(value["fi"]),
			OptionIndex: intValue(value["oi"]),
			Action:      action,
		}
	} else {
		approvalID, _ := value["a"].(string)
		decision, _ := value["d"].(string)
		if approvalID == "" || decision == "" {
			return toast("无效操作", "error"), nil
		}
		in.Kind = domain.InboundApproval
		in.Approval = &domain.ApprovalDecision{
			ApprovalID: approvalID,
			Decision:   domain.Decision(decision),
		}
	}
	if event.EventV2Base != nil && event.EventV2Base.Header != nil {
		in.EventID = "card:" + event.EventV2Base.Header.EventID
	}
	if event.Event.Context != nil {
		in.ChatID = event.Event.Context.OpenChatID
		in.MessageID = event.Event.Context.OpenMessageID
	}
	// Updates made while handling this callback belong in the callback
	// response, not in a PATCH that races it.
	state := &cardCallbackState{messageID: in.MessageID}
	ctx = context.WithValue(ctx, cardCallbackKey{}, state)
	if err := handler.Handle(ctx, in); err != nil {
		b.log.Warn("feishu card action failed", "error", err)
		return toast("处理失败", "error"), nil
	}
	resp := toast(toastText, "success")
	resp.Card = state.updatedCard()
	return resp, nil
}

func intValue(v any) int {
	switch n := v.(type) {
	case string:
		i, _ := strconv.Atoi(n)
		return i
	case float64:
		return int(n)
	case int:
		return n
	default:
		return 0
	}
}

func toast(content, kind string) *callback.CardActionTriggerResponse {
	return &callback.CardActionTriggerResponse{
		Toast: &callback.Toast{Type: kind, Content: content},
	}
}

func (b *Bot) Send(ctx context.Context, chat domain.ChatRef, msg domain.Outbound) (domain.MessageRef, error) {
	var ref domain.MessageRef
	if len(msg.Files) == 0 || msg.HasTextContent() {
		content, err := cardJSON(msg)
		if err != nil {
			return domain.MessageRef{}, err
		}
		created, err := b.sendRawMessage(ctx, chat, larkim.MsgTypeInteractive, content)
		if err != nil {
			return domain.MessageRef{}, err
		}
		ref = created
	}
	for _, file := range msg.Files {
		created, err := b.sendFile(ctx, chat, file)
		if err != nil {
			return ref, err
		}
		ref = created
	}
	return ref, nil
}

func (b *Bot) sendRawMessage(ctx context.Context, chat domain.ChatRef, msgType, content string) (domain.MessageRef, error) {
	req := larkim.NewCreateMessageReqBuilder().
		ReceiveIdType(larkim.CreateMessageV1ReceiveIDTypeChatId).
		Body(larkim.NewCreateMessageReqBodyBuilder().
			ReceiveId(chat.ChatID).
			MsgType(msgType).
			Content(content).
			Build()).
		Build()
	resp, err := b.api.Im.Message.Create(ctx, req)
	if err != nil {
		return domain.MessageRef{}, err
	}
	if !resp.Success() {
		return domain.MessageRef{}, fmt.Errorf("feishu create message: code=%d msg=%s", resp.Code, resp.Msg)
	}
	if resp.Data == nil || resp.Data.MessageId == nil {
		return domain.MessageRef{}, errors.New("feishu returned no message id")
	}
	return domain.MessageRef{ChatRef: chat, MessageID: *resp.Data.MessageId}, nil
}

func (b *Bot) Update(ctx context.Context, ref domain.MessageRef, msg domain.Outbound) error {
	content, err := cardJSON(msg)
	if err != nil {
		return err
	}
	if state, ok := ctx.Value(cardCallbackKey{}).(*cardCallbackState); ok && state.capture(ref.MessageID, content) {
		// A card callback is in flight: the updated card travels in the
		// callback response so Feishu applies it without a client-side reset.
		return nil
	}
	req := larkim.NewPatchMessageReqBuilder().
		MessageId(ref.MessageID).
		Body(larkim.NewPatchMessageReqBodyBuilder().Content(content).Build()).
		Build()
	resp, err := b.api.Im.Message.Patch(ctx, req)
	if err != nil {
		return err
	}
	if !resp.Success() {
		return fmt.Errorf("feishu patch message: code=%d msg=%s", resp.Code, resp.Msg)
	}
	return nil
}
