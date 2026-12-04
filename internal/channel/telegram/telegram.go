package telegram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

type Bot struct {
	token string
	log   *slog.Logger

	mu  sync.RWMutex
	api *tgbotapi.BotAPI
}

func New(token string, log *slog.Logger) (*Bot, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, errors.New("telegram bot token is empty")
	}
	if log == nil {
		log = slog.Default()
	}
	// The SDK embeds the token in request URLs, so its default error logger can
	// leak it. Route both SDK logs and returned errors through redaction.
	_ = tgbotapi.SetLogger(sdkLogger{log: log, secret: token})
	return &Bot{token: token, log: log}, nil
}

type sdkLogger struct {
	log    *slog.Logger
	secret string
}

func (l sdkLogger) Println(v ...any) {
	l.log.Warn("telegram sdk", "message", redactSecret(fmt.Sprint(v...), l.secret))
}

func (l sdkLogger) Printf(format string, v ...any) {
	l.log.Warn("telegram sdk", "message", redactSecret(fmt.Sprintf(format, v...), l.secret))
}

func redactSecret(message, secret string) string {
	if secret == "" {
		return message
	}
	return strings.ReplaceAll(message, secret, "<telegram-token>")
}

func (b *Bot) Name() domain.Platform { return domain.PlatformTelegram }

// Run keeps the Telegram channel alive independently of process startup. A
// transient proxy/network failure must not take down Feishu or the HTTP API.
func (b *Bot) Run(ctx context.Context, handler domain.Handler) error {
	for {
		api, err := b.connect()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			b.log.Warn("telegram connect failed; retrying", "error", err)
			if !sleepContext(ctx, 5*time.Second) {
				return ctx.Err()
			}
			continue
		}
		b.setAPI(api)
		b.log.Info("telegram authenticated", "username", api.Self.UserName)

		err = b.poll(ctx, handler, api)
		b.setAPI(nil)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			b.log.Warn("telegram polling stopped; reconnecting", "error", err)
		}
		if !sleepContext(ctx, 3*time.Second) {
			return ctx.Err()
		}
	}
}

func (b *Bot) connect() (*tgbotapi.BotAPI, error) {
	client := &http.Client{Timeout: 20 * time.Second}
	api, err := tgbotapi.NewBotAPIWithClient(b.token, tgbotapi.APIEndpoint, client)
	if err != nil {
		return nil, fmt.Errorf("telegram auth failed: %s", redactSecret(err.Error(), b.token))
	}
	return api, nil
}

func (b *Bot) poll(ctx context.Context, handler domain.Handler, api *tgbotapi.BotAPI) error {
	u := tgbotapi.NewUpdate(0)
	u.Timeout = 10
	updates := api.GetUpdatesChan(u)
	defer api.StopReceivingUpdates()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case update, ok := <-updates:
			if !ok {
				return errors.New("telegram update stream closed")
			}
			if err := b.dispatch(ctx, handler, api, update); err != nil {
				b.log.Warn("telegram event failed", "error", err)
			}
		}
	}
}

func (b *Bot) setAPI(api *tgbotapi.BotAPI) {
	b.mu.Lock()
	b.api = api
	b.mu.Unlock()
}

func (b *Bot) client() (*tgbotapi.BotAPI, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.api == nil {
		return nil, errors.New("telegram is not connected yet")
	}
	return b.api, nil
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (b *Bot) dispatch(ctx context.Context, handler domain.Handler, api *tgbotapi.BotAPI, update tgbotapi.Update) error {
	if update.CallbackQuery != nil {
		cb := update.CallbackQuery
		id, decision, ok := parseCallback(cb.Data)
		if !ok {
			_, _ = api.Request(tgbotapi.NewCallback(cb.ID, "无效操作"))
			return nil
		}
		_, _ = api.Request(tgbotapi.NewCallback(cb.ID, "已收到"))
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
	api, err := b.client()
	if err != nil {
		return domain.MessageRef{}, err
	}
	chatID, err := strconv.ParseInt(chat.ChatID, 10, 64)
	if err != nil {
		return domain.MessageRef{}, fmt.Errorf("invalid telegram chat id %q: %w", chat.ChatID, err)
	}
	out := tgbotapi.NewMessage(chatID, formatOutbound(msg))
	out.ParseMode = tgbotapi.ModeHTML
	out.DisableWebPagePreview = true
	if msg.Approval != nil {
		out.ReplyMarkup = approvalKeyboard(msg.Approval.ID)
	}
	sent, err := api.Send(out)
	if err != nil {
		return domain.MessageRef{}, b.wrapError(err)
	}
	return domain.MessageRef{
		ChatRef:   chat,
		MessageID: strconv.Itoa(sent.MessageID),
	}, nil
}

func (b *Bot) Update(ctx context.Context, ref domain.MessageRef, msg domain.Outbound) error {
	api, err := b.client()
	if err != nil {
		return err
	}
	chatID, err := strconv.ParseInt(ref.ChatID, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid telegram chat id %q: %w", ref.ChatID, err)
	}
	messageID, err := strconv.Atoi(ref.MessageID)
	if err != nil {
		return fmt.Errorf("invalid telegram message id %q: %w", ref.MessageID, err)
	}
	edit := tgbotapi.NewEditMessageText(chatID, messageID, formatOutbound(msg))
	edit.ParseMode = tgbotapi.ModeHTML
	edit.DisableWebPagePreview = true
	if _, err := api.Send(edit); err != nil {
		return b.wrapError(err)
	}
	if msg.ClearKeyboard {
		// Remove stale inline buttons after the approval is resolved. A
		// "message is not modified" error is harmless here.
		clear := tgbotapi.NewEditMessageReplyMarkup(chatID, messageID, tgbotapi.InlineKeyboardMarkup{
			InlineKeyboard: [][]tgbotapi.InlineKeyboardButton{},
		})
		if _, err := api.Send(clear); err != nil && !strings.Contains(strings.ToLower(err.Error()), "not modified") {
			b.log.Debug("clear telegram keyboard failed", "error", b.wrapError(err))
		}
	}
	return nil
}

func (b *Bot) wrapError(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(redactSecret(err.Error(), b.token))
}

func approvalKeyboard(id string) tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("允许一次", "ap:"+id+":once"),
			tgbotapi.NewInlineKeyboardButtonData("拒绝", "ap:"+id+":reject"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData("总是允许", "ap:"+id+":always"),
		),
	)
}
