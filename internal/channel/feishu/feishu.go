package feishu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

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
	if msg.MessageType == nil || *msg.MessageType != larkim.MsgTypeText {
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
	var content struct {
		Text string `json:"text"`
	}
	if msg.Content != nil {
		_ = json.Unmarshal([]byte(*msg.Content), &content)
	}
	text := strings.TrimSpace(mentionPattern.ReplaceAllString(content.Text, ""))
	if text == "" {
		return nil
	}
	in := domain.Inbound{
		Kind:     domain.InboundMessage,
		Platform: domain.PlatformFeishu,
		UserID:   openID,
		Text:     text,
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
	approvalID, _ := value["a"].(string)
	decision, _ := value["d"].(string)
	if approvalID == "" || decision == "" {
		return toast("无效操作", "error"), nil
	}
	in := domain.Inbound{
		Kind:     domain.InboundApproval,
		Platform: domain.PlatformFeishu,
		UserID:   event.Event.Operator.OpenID,
		Approval: &domain.ApprovalDecision{
			ApprovalID: approvalID,
			Decision:   domain.Decision(decision),
		},
	}
	if event.EventV2Base != nil && event.EventV2Base.Header != nil {
		in.EventID = "card:" + event.EventV2Base.Header.EventID
	}
	if event.Event.Context != nil {
		in.ChatID = event.Event.Context.OpenChatID
		in.MessageID = event.Event.Context.OpenMessageID
	}
	if err := handler.Handle(ctx, in); err != nil {
		b.log.Warn("feishu card action failed", "error", err)
		return toast("处理失败", "error"), nil
	}
	return toast("已处理", "success"), nil
}

func toast(content, kind string) *callback.CardActionTriggerResponse {
	return &callback.CardActionTriggerResponse{
		Toast: &callback.Toast{Type: kind, Content: content},
	}
}

func (b *Bot) Send(ctx context.Context, chat domain.ChatRef, msg domain.Outbound) (domain.MessageRef, error) {
	content, err := cardJSON(msg)
	if err != nil {
		return domain.MessageRef{}, err
	}
	req := larkim.NewCreateMessageReqBuilder().
		ReceiveIdType(larkim.CreateMessageV1ReceiveIDTypeChatId).
		Body(larkim.NewCreateMessageReqBodyBuilder().
			ReceiveId(chat.ChatID).
			MsgType(larkim.MsgTypeInteractive).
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
