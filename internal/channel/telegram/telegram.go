package telegram

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"strconv"
	"strings"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

type Bot struct {
	api *tgbotapi.BotAPI
	log *slog.Logger
}

func New(token string, log *slog.Logger) (*Bot, error) {
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("telegram bot token is empty")
	}
	api, err := tgbotapi.NewBotAPI(token)
	if err != nil {
		return nil, fmt.Errorf("telegram auth: %w", err)
	}
	if log == nil {
		log = slog.Default()
	}
	log.Info("telegram authenticated", "username", api.Self.UserName)
	return &Bot{api: api, log: log}, nil
}

func (b *Bot) Name() domain.Platform { return domain.PlatformTelegram }

func (b *Bot) Run(ctx context.Context, handler domain.Handler) error {
	u := tgbotapi.NewUpdate(0)
	u.Timeout = 30
	updates := b.api.GetUpdatesChan(u)
	defer b.api.StopReceivingUpdates()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case update, ok := <-updates:
			if !ok {
				return errors.New("telegram update stream closed")
			}
			if err := b.dispatch(ctx, handler, update); err != nil {
				b.log.Warn("telegram event failed", "error", err)
			}
		}
	}
}

func (b *Bot) dispatch(ctx context.Context, handler domain.Handler, update tgbotapi.Update) error {
	if update.CallbackQuery != nil {
		cb := update.CallbackQuery
		id, decision, ok := parseCallback(cb.Data)
		if !ok {
			_, _ = b.api.Request(tgbotapi.NewCallback(cb.ID, "无效操作"))
			return nil
		}
		_, _ = b.api.Request(tgbotapi.NewCallback(cb.ID, "已收到"))
		chatID, messageID := "", ""
		if cb.Message != nil {
			chatID = strconv.FormatInt(cb.Message.Chat.ID, 10)
			messageID = strconv.Itoa(cb.Message.MessageID)
		}
		return handler.Handle(ctx, domain.Inbound{
			Kind:      domain.InboundApproval,
			Platform:  domain.PlatformTelegram,
			EventID:   "cb:" + cb.ID,
			UserID:    strconv.FormatInt(cb.From.ID, 10),
			ChatID:    chatID,
			MessageID: messageID,
			Approval:  &domain.ApprovalDecision{ApprovalID: id, Decision: decision},
		})
	}
	if update.Message == nil || update.Message.From == nil || update.Message.From.IsBot {
		return nil
	}
	msg := update.Message
	if strings.TrimSpace(msg.Text) == "" {
		return nil
	}
	return handler.Handle(ctx, domain.Inbound{
		Kind:      domain.InboundMessage,
		Platform:  domain.PlatformTelegram,
		EventID:   fmt.Sprintf("msg:%d", update.UpdateID),
		UserID:    strconv.FormatInt(msg.From.ID, 10),
		ChatID:    strconv.FormatInt(msg.Chat.ID, 10),
		MessageID: strconv.Itoa(msg.MessageID),
		Text:      msg.Text,
	})
}

func parseCallback(data string) (string, domain.Decision, bool) {
	parts := strings.Split(data, ":")
	if len(parts) != 3 || parts[0] != "ap" || parts[1] == "" {
		return "", "", false
	}
	switch domain.Decision(parts[2]) {
	case domain.DecisionOnce, domain.DecisionAlways, domain.DecisionReject:
		return parts[1], domain.Decision(parts[2]), true
	default:
		return "", "", false
	}
}

func (b *Bot) Send(ctx context.Context, chat domain.ChatRef, msg domain.Outbound) (domain.MessageRef, error) {
	chatID, err := strconv.ParseInt(chat.ChatID, 10, 64)
	if err != nil {
		return domain.MessageRef{}, fmt.Errorf("invalid telegram chat id %q: %w", chat.ChatID, err)
	}
	out := tgbotapi.NewMessage(chatID, formatText(msg.Text))
	out.ParseMode = tgbotapi.ModeHTML
	out.DisableWebPagePreview = true
	if msg.Approval != nil {
		out.ReplyMarkup = approvalKeyboard(msg.Approval.ID)
	}
	sent, err := b.api.Send(out)
	if err != nil {
		return domain.MessageRef{}, err
	}
	return domain.MessageRef{
		ChatRef:   chat,
		MessageID: strconv.Itoa(sent.MessageID),
	}, nil
}

func (b *Bot) Update(ctx context.Context, ref domain.MessageRef, msg domain.Outbound) error {
	chatID, err := strconv.ParseInt(ref.ChatID, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid telegram chat id %q: %w", ref.ChatID, err)
	}
	messageID, err := strconv.Atoi(ref.MessageID)
	if err != nil {
		return fmt.Errorf("invalid telegram message id %q: %w", ref.MessageID, err)
	}
	edit := tgbotapi.NewEditMessageText(chatID, messageID, formatText(msg.Text))
	edit.ParseMode = tgbotapi.ModeHTML
	edit.DisableWebPagePreview = true
	if _, err := b.api.Send(edit); err != nil {
		return err
	}
	if msg.Approval == nil {
		// Remove stale inline buttons after the approval is resolved. A
		// "message is not modified" error is harmless here.
		clear := tgbotapi.NewEditMessageReplyMarkup(chatID, messageID, tgbotapi.InlineKeyboardMarkup{
			InlineKeyboard: [][]tgbotapi.InlineKeyboardButton{},
		})
		if _, err := b.api.Send(clear); err != nil && !strings.Contains(strings.ToLower(err.Error()), "not modified") {
			b.log.Debug("clear telegram keyboard failed", "error", err)
		}
	}
	return nil
}

func approvalKeyboard(id string) tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("允许一次", "ap:"+id+":once"),
			tgbotapi.NewInlineKeyboardButtonData("总是允许", "ap:"+id+":always"),
			tgbotapi.NewInlineKeyboardButtonData("拒绝", "ap:"+id+":reject"),
		),
	)
}

func formatText(s string) string {
	const limit = 3900
	if runes := []rune(s); len(runes) > limit {
		s = string(runes[:limit]) + "…"
	}
	return html.EscapeString(s)
}
