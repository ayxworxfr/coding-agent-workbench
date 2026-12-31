package telegram

import (
	"context"
	"encoding/json"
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

	pollRetryDelay time.Duration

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
	return &Bot{token: token, log: log, pollRetryDelay: 3 * time.Second}, nil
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
	offset := 0
	retryDelay := b.pollRetryDelay
	if retryDelay <= 0 {
		retryDelay = 3 * time.Second
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		resp, err := b.getUpdates(ctx, api, offset)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			b.log.Warn("telegram poll failed; retrying", "error", b.wrapError(err))
			if !sleepContext(ctx, retryDelay) {
				return ctx.Err()
			}
			continue
		}
		var rawUpdates []rawUpdate
		if err := json.Unmarshal(resp.Result, &rawUpdates); err != nil {
			return b.wrapError(fmt.Errorf("decode telegram updates: %w", err))
		}
		for _, raw := range rawUpdates {
			if raw.UpdateID >= offset {
				offset = raw.UpdateID + 1
			}
			update, threadID, err := decodeRawUpdate(raw)
			if err != nil {
				b.log.Warn("telegram update decode failed", "error", b.wrapError(err))
				continue
			}
			if err := b.dispatchThread(ctx, handler, api, update, threadID); err != nil {
				b.log.Warn("telegram event failed", "error", err)
			}
		}
	}
}

// getUpdates runs the blocking long poll in a goroutine so context
// cancellation can interrupt shutdown even though MakeRequest has no context
// parameter.
func (b *Bot) getUpdates(ctx context.Context, api *tgbotapi.BotAPI, offset int) (*tgbotapi.APIResponse, error) {
	type result struct {
		resp *tgbotapi.APIResponse
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		resp, err := api.MakeRequest("getUpdates", tgbotapi.Params{
			"offset":  strconv.Itoa(offset),
			"timeout": "10",
		})
		ch <- result{resp: resp, err: err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-ch:
		return r.resp, r.err
	}
}

// rawUpdate keeps message/callback raw so message_thread_id survives the
// pinned tgbotapi version, whose structs predate forum topics.
type rawUpdate struct {
	UpdateID      int             `json:"update_id"`
	Message       json.RawMessage `json:"message,omitempty"`
	CallbackQuery json.RawMessage `json:"callback_query,omitempty"`
}

func parseMessageThreadID(raw json.RawMessage) int {
	var v struct {
		MessageThreadID int `json:"message_thread_id"`
	}
	_ = json.Unmarshal(raw, &v)
	return v.MessageThreadID
}

func decodeRawUpdate(raw rawUpdate) (tgbotapi.Update, string, error) {
	update := tgbotapi.Update{UpdateID: raw.UpdateID}
	if len(raw.Message) > 0 {
		if err := json.Unmarshal(raw.Message, &update.Message); err != nil {
			return update, "", err
		}
		if id := parseMessageThreadID(raw.Message); id > 0 {
			return update, strconv.Itoa(id), nil
		}
		return update, "", nil
	}
	if len(raw.CallbackQuery) > 0 {
		if err := json.Unmarshal(raw.CallbackQuery, &update.CallbackQuery); err != nil {
			return update, "", err
		}
		var cb struct {
			Message *struct {
				MessageThreadID int `json:"message_thread_id"`
			} `json:"message"`
		}
		_ = json.Unmarshal(raw.CallbackQuery, &cb)
		if cb.Message != nil && cb.Message.MessageThreadID > 0 {
			return update, strconv.Itoa(cb.Message.MessageThreadID), nil
		}
		return update, "", nil
	}
	return update, "", nil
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
	return b.dispatchThread(ctx, handler, api, update, "")
}

func (b *Bot) dispatchThread(ctx context.Context, handler domain.Handler, api *tgbotapi.BotAPI, update tgbotapi.Update, threadID string) error {
	if update.CallbackQuery != nil {
		cb := update.CallbackQuery
		chatID, messageID := "", ""
		if cb.Message != nil {
			chatID = strconv.FormatInt(cb.Message.Chat.ID, 10)
			messageID = strconv.Itoa(cb.Message.MessageID)
		}
		in := domain.Inbound{
			Platform:  domain.PlatformTelegram,
			EventID:   "cb:" + cb.ID,
			UserID:    strconv.FormatInt(cb.From.ID, 10),
			ChatID:    chatID,
			ThreadID:  threadID,
			MessageID: messageID,
		}
		toastText := "已收到"
		if choice, ok := parseFormCallback(cb.Data); ok {
			in.Kind = domain.InboundForm
			in.Form = &choice
			switch choice.Action {
			case domain.FormSubmit:
				toastText = "已提交"
			case domain.FormCancel:
				toastText = "已取消"
			default:
				toastText = "已选择"
			}
		} else {
			id, decision, ok := parseCallback(cb.Data)
			if !ok {
				_, _ = api.Request(tgbotapi.NewCallback(cb.ID, "无效操作"))
				return nil
			}
			in.Kind = domain.InboundApproval
			in.Approval = &domain.ApprovalDecision{ApprovalID: id, Decision: decision}
		}
		_, _ = api.Request(tgbotapi.NewCallback(cb.ID, toastText))
		return handler.Handle(ctx, in)
	}
	if update.Message == nil || update.Message.From == nil || update.Message.From.IsBot {
		return nil
	}
	msg := update.Message
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		text = strings.TrimSpace(msg.Caption)
	}
	files := telegramMessageFiles(api, b.token, msg)
	if msg.ReplyToMessage != nil {
		files = append(files, telegramMessageFiles(api, b.token, msg.ReplyToMessage)...)
	}
	if text == "" && len(files) == 0 {
		return nil
	}
	return handler.Handle(ctx, domain.Inbound{
		Kind:      domain.InboundMessage,
		Platform:  domain.PlatformTelegram,
		EventID:   fmt.Sprintf("msg:%d", update.UpdateID),
		UserID:    strconv.FormatInt(msg.From.ID, 10),
		ChatID:    strconv.FormatInt(msg.Chat.ID, 10),
		ThreadID:  threadID,
		MessageID: strconv.Itoa(msg.MessageID),
		Text:      text,
		Files:     files,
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

// parseFormCallback accepts "fq:<id>:<field>:<option>", "fq:<id>:submit" and
// "fq:<id>:cancel". Indexes keep the payload well below Telegram's 64-byte
// callback_data limit even for long option labels.
func parseFormCallback(data string) (domain.FormChoice, bool) {
	parts := strings.Split(data, ":")
	if len(parts) < 3 || parts[0] != "fq" || parts[1] == "" {
		return domain.FormChoice{}, false
	}
	choice := domain.FormChoice{FormID: parts[1]}
	if len(parts) == 4 {
		fieldIndex, err1 := strconv.Atoi(parts[2])
		optionIndex, err2 := strconv.Atoi(parts[3])
		if err1 != nil || err2 != nil || fieldIndex < 0 || optionIndex < 0 {
			return domain.FormChoice{}, false
		}
		choice.Action = domain.FormChoose
		choice.FieldIndex = fieldIndex
		choice.OptionIndex = optionIndex
		return choice, true
	}
	if len(parts) != 3 {
		return domain.FormChoice{}, false
	}
	switch domain.FormAction(parts[2]) {
	case domain.FormSubmit, domain.FormCancel:
		choice.Action = domain.FormAction(parts[2])
		return choice, true
	default:
		return domain.FormChoice{}, false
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
	threadID, err := b.threadIDFor(chat)
	if err != nil {
		return domain.MessageRef{}, err
	}
	var ref domain.MessageRef
	if len(msg.Files) == 0 || msg.HasTextContent() {
		chunks := formatChunks(msg)
		if threadID > 0 {
			var markup any
			if msg.Approval != nil {
				markup = approvalKeyboard(msg.Approval.ID)
			} else if msg.Form != nil {
				markup = formKeyboard(*msg.Form)
			}
			messageID, err := b.sendMessageThread(ctx, api, chatID, threadID, chunks[0], markup)
			if err != nil {
				return domain.MessageRef{}, b.wrapError(err)
			}
			ref = domain.MessageRef{
				ChatRef:   chat,
				MessageID: strconv.Itoa(messageID),
			}
			for _, chunk := range chunks[1:] {
				if _, err := b.sendMessageThread(ctx, api, chatID, threadID, chunk, nil); err != nil {
					b.log.Warn("telegram overflow chunk failed", "error", b.wrapError(err))
				}
			}
		} else {
			out := tgbotapi.NewMessage(chatID, chunks[0])
			out.ParseMode = tgbotapi.ModeHTML
			out.DisableWebPagePreview = true
			if msg.Approval != nil {
				out.ReplyMarkup = approvalKeyboard(msg.Approval.ID)
			}
			if msg.Form != nil {
				out.ReplyMarkup = formKeyboard(*msg.Form)
			}
			sent, err := b.sendWithRetry(ctx, api, out)
			if err != nil {
				return domain.MessageRef{}, b.wrapError(err)
			}
			ref = domain.MessageRef{
				ChatRef:   chat,
				MessageID: strconv.Itoa(sent.MessageID),
			}
			// A one-shot notice can be longer than one Telegram message; deliver the
			// rest as follow-up messages. Run updates are chunked by Update instead.
			for _, chunk := range chunks[1:] {
				extra := tgbotapi.NewMessage(chatID, chunk)
				extra.ParseMode = tgbotapi.ModeHTML
				extra.DisableWebPagePreview = true
				if _, err := b.sendWithRetry(ctx, api, extra); err != nil {
					b.log.Warn("telegram overflow chunk failed", "error", b.wrapError(err))
				}
			}
		}
	}
	for _, file := range msg.Files {
		created, err := b.sendFile(ctx, api, chat, chatID, threadID, file)
		if err != nil {
			return ref, err
		}
		ref = created
	}
	return ref, nil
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
	rendered := renderOutbound(msg)
	chunks := splitHTML(rendered, telegramBudget)
	if len(chunks) == 0 {
		chunks = []string{"（无内容）"}
	}
	text := chunks[0]
	if !msg.Final && len(chunks) > 1 {
		// While a long answer streams, follow its tail so updates stay
		// visible; the final update replaces this with the full answer.
		text = streamingText(rendered, msg.Title)
	}
	edit := tgbotapi.NewEditMessageText(chatID, messageID, text)
	edit.ParseMode = tgbotapi.ModeHTML
	edit.DisableWebPagePreview = true
	if _, err := b.sendWithRetry(ctx, api, edit); err != nil && !isNotModified(err) {
		return b.wrapError(err)
	}
	if msg.Form != nil {
		markup := tgbotapi.NewEditMessageReplyMarkup(chatID, messageID, formKeyboard(*msg.Form))
		if _, err := b.sendWithRetry(ctx, api, markup); err != nil && !isNotModified(err) {
			return b.wrapError(err)
		}
	} else if msg.ClearKeyboard {
		// Remove stale inline buttons after the approval or form is resolved.
		clear := tgbotapi.NewEditMessageReplyMarkup(chatID, messageID, tgbotapi.InlineKeyboardMarkup{
			InlineKeyboard: [][]tgbotapi.InlineKeyboardButton{},
		})
		if _, err := b.sendWithRetry(ctx, api, clear); err != nil && !isNotModified(err) {
			b.log.Debug("clear telegram keyboard failed", "error", b.wrapError(err))
		}
	}
	if msg.Final {
		threadID, _ := b.threadIDFor(ref.ChatRef)
		for _, chunk := range chunks[1:] {
			if threadID > 0 {
				if _, err := b.sendMessageThread(ctx, api, chatID, threadID, chunk, nil); err != nil {
					b.log.Warn("telegram overflow chunk failed", "error", b.wrapError(err))
				}
				continue
			}
			extra := tgbotapi.NewMessage(chatID, chunk)
			extra.ParseMode = tgbotapi.ModeHTML
			extra.DisableWebPagePreview = true
			if _, err := b.sendWithRetry(ctx, api, extra); err != nil {
				b.log.Warn("telegram overflow chunk failed", "error", b.wrapError(err))
			}
		}
	}
	return nil
}

func (b *Bot) threadIDFor(chat domain.ChatRef) (int, error) {
	raw := strings.TrimSpace(chat.ThreadID)
	if raw == "" {
		return 0, nil
	}
	id, err := strconv.Atoi(raw)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid telegram thread id %q", chat.ThreadID)
	}
	return id, nil
}

func (b *Bot) sendMessageThread(ctx context.Context, api *tgbotapi.BotAPI, chatID int64, threadID int, text string, markup any) (int, error) {
	params := tgbotapi.Params{
		"chat_id":                  strconv.FormatInt(chatID, 10),
		"message_thread_id":        strconv.Itoa(threadID),
		"text":                     text,
		"parse_mode":               tgbotapi.ModeHTML,
		"disable_web_page_preview": "true",
	}
	if markup != nil {
		raw, err := json.Marshal(markup)
		if err != nil {
			return 0, err
		}
		params["reply_markup"] = string(raw)
	}
	resp, err := b.rawRequestWithRetry(ctx, api, "sendMessage", params, nil)
	if err != nil {
		return 0, err
	}
	var out struct {
		MessageID int `json:"message_id"`
	}
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		return 0, fmt.Errorf("decode sendMessage result: %w", err)
	}
	if out.MessageID == 0 {
		return 0, errors.New("telegram returned no message_id")
	}
	return out.MessageID, nil
}

func (b *Bot) rawRequestWithRetry(ctx context.Context, api *tgbotapi.BotAPI, endpoint string, params tgbotapi.Params, files []tgbotapi.RequestFile) (*tgbotapi.APIResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		var (
			resp *tgbotapi.APIResponse
			err  error
		)
		if len(files) > 0 {
			resp, err = api.UploadFiles(endpoint, params, files)
		} else {
			resp, err = api.MakeRequest(endpoint, params)
		}
		if err == nil {
			return resp, nil
		}
		lastErr = err
		wait, ok := telegramRetryAfter(err)
		if !ok || attempt == 2 {
			return resp, err
		}
		b.log.Warn("telegram rate limited; retrying", "wait", wait)
		if !sleepContext(ctx, wait) {
			return nil, ctx.Err()
		}
	}
	return nil, lastErr
}

// sendWithRetry retries Telegram API calls that hit flood control (429),
// honoring retry_after. Without this, a rate-limited final edit would drop the
// terminal state on the floor.
func (b *Bot) sendWithRetry(ctx context.Context, api *tgbotapi.BotAPI, c tgbotapi.Chattable) (tgbotapi.Message, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var (
		msg tgbotapi.Message
		err error
	)
	for attempt := 0; attempt < 3; attempt++ {
		msg, err = api.Send(c)
		if err == nil {
			return msg, nil
		}
		wait, ok := telegramRetryAfter(err)
		if !ok || attempt == 2 {
			return msg, err
		}
		b.log.Warn("telegram rate limited; retrying", "wait", wait)
		if !sleepContext(ctx, wait) {
			return msg, ctx.Err()
		}
	}
	return msg, err
}

func telegramRetryAfter(err error) (time.Duration, bool) {
	var apiErr *tgbotapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusTooManyRequests {
		return 0, false
	}
	wait := time.Duration(apiErr.RetryAfter) * time.Second
	if wait <= 0 {
		wait = time.Second
	}
	if wait > 10*time.Second {
		wait = 10 * time.Second
	}
	return wait, true
}

func isNotModified(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "not modified")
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

func formKeyboard(p domain.FormPrompt) tgbotapi.InlineKeyboardMarkup {
	var rows [][]tgbotapi.InlineKeyboardButton
	for _, field := range p.Fields {
		for optionIndex, option := range field.Options {
			label := option.Label
			if option.Selected {
				label = "✅ " + label
			}
			// Keep the button text within Telegram's limit after the prefix.
			label = truncateRunes(label, 64)
			data := fmt.Sprintf("fq:%s:%d:%d", p.ID, field.Index, optionIndex)
			rows = append(rows, tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData(label, data),
			))
		}
	}
	footer := []tgbotapi.InlineKeyboardButton{
		tgbotapi.NewInlineKeyboardButtonData("取消", "fq:"+p.ID+":cancel"),
	}
	if p.SubmitAllowed {
		label := p.SubmitLabel
		if label == "" {
			label = "提交"
		}
		footer = append(footer, tgbotapi.NewInlineKeyboardButtonData(label, "fq:"+p.ID+":submit"))
	}
	rows = append(rows, footer)
	return tgbotapi.NewInlineKeyboardMarkup(rows...)
}
