package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

var telegramFileClient = &http.Client{Timeout: 2 * time.Minute}

// telegramMessageFiles extracts the single media attachment a Telegram
// message may carry. The returned file downloads lazily so an unauthorized
// sender's upload never reaches Telegram's file servers.
func telegramMessageFiles(api *tgbotapi.BotAPI, token string, msg *tgbotapi.Message) []domain.InboundFile {
	if msg == nil {
		return nil
	}
	var (
		fileID, name, mimeType string
		size                   int64
	)
	switch {
	case msg.Animation != nil:
		fileID = msg.Animation.FileID
		name = msg.Animation.FileName
		if name == "" {
			name = "animation.mp4"
		}
		mimeType = msg.Animation.MimeType
		size = int64(msg.Animation.FileSize)
	case msg.Document != nil:
		fileID = msg.Document.FileID
		name = msg.Document.FileName
		if name == "" {
			name = "document"
		}
		mimeType = msg.Document.MimeType
		size = int64(msg.Document.FileSize)
	case len(msg.Photo) > 0:
		best := msg.Photo[len(msg.Photo)-1]
		for _, photo := range msg.Photo {
			if photoArea(photo) > photoArea(best) {
				best = photo
			}
		}
		fileID = best.FileID
		name = "photo.jpg"
		mimeType = "image/jpeg"
		size = int64(best.FileSize)
	case msg.Audio != nil:
		fileID = msg.Audio.FileID
		name = msg.Audio.FileName
		if name == "" {
			name = "audio" + extensionForMIME(msg.Audio.MimeType)
		}
		mimeType = msg.Audio.MimeType
		size = int64(msg.Audio.FileSize)
	case msg.Video != nil:
		fileID = msg.Video.FileID
		name = msg.Video.FileName
		if name == "" {
			name = "video.mp4"
		}
		mimeType = msg.Video.MimeType
		size = int64(msg.Video.FileSize)
	case msg.Voice != nil:
		fileID = msg.Voice.FileID
		name = "voice.ogg"
		mimeType = msg.Voice.MimeType
		if mimeType == "" {
			mimeType = "audio/ogg"
		}
		size = int64(msg.Voice.FileSize)
	case msg.VideoNote != nil:
		fileID = msg.VideoNote.FileID
		name = "video_note.mp4"
		mimeType = "video/mp4"
		size = int64(msg.VideoNote.FileSize)
	default:
		return nil
	}
	if fileID == "" {
		return nil
	}
	if name == "" {
		name = "file"
	}
	return []domain.InboundFile{{
		Name: name,
		MIME: mimeType,
		Size: size,
		Open: telegramOpener(api, token, fileID),
	}}
}

func photoArea(photo tgbotapi.PhotoSize) int {
	return photo.Width * photo.Height
}

func extensionForMIME(mimeType string) string {
	switch strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0])) {
	case "audio/mpeg":
		return ".mp3"
	case "audio/mp4", "audio/x-m4a":
		return ".m4a"
	case "audio/ogg", "audio/opus":
		return ".ogg"
	default:
		return ""
	}
}

func telegramOpener(api *tgbotapi.BotAPI, token, fileID string) func(context.Context) (io.ReadCloser, error) {
	return func(ctx context.Context) (io.ReadCloser, error) {
		if api == nil {
			return nil, errors.New("telegram is not connected yet")
		}
		file, err := api.GetFile(tgbotapi.FileConfig{FileID: fileID})
		if err != nil {
			return nil, errors.New(redactSecret(err.Error(), token))
		}
		if file.FilePath == "" {
			return nil, errors.New("telegram returned no file path")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, file.Link(token), nil)
		if err != nil {
			return nil, errors.New(redactSecret(err.Error(), token))
		}
		resp, err := telegramFileClient.Do(req)
		if err != nil {
			return nil, errors.New(redactSecret(err.Error(), token))
		}
		if resp.StatusCode != http.StatusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			return nil, fmt.Errorf("telegram file download failed: HTTP %d", resp.StatusCode)
		}
		return resp.Body, nil
	}
}

func (b *Bot) sendFile(ctx context.Context, api *tgbotapi.BotAPI, chat domain.ChatRef, chatID int64, threadID int, file domain.FileAttachment) (domain.MessageRef, error) {
	if len(file.Data) == 0 {
		return domain.MessageRef{}, errors.New("telegram: empty file")
	}
	name := strings.TrimSpace(file.Name)
	if name == "" {
		name = "file"
	}
	payload := tgbotapi.FileBytes{Name: name, Bytes: file.Data}
	if threadID > 0 {
		return b.sendFileThread(ctx, api, chat, chatID, threadID, file, payload)
	}
	if isTelegramPhoto(file) {
		sent, err := api.Send(tgbotapi.NewPhoto(chatID, payload))
		if err == nil {
			return domain.MessageRef{ChatRef: chat, MessageID: fmt.Sprintf("%d", sent.MessageID)}, nil
		}
		b.log.Warn("telegram photo send failed; falling back to document", "error", b.wrapError(err))
	}
	sent, err := api.Send(tgbotapi.NewDocument(chatID, payload))
	if err != nil {
		return domain.MessageRef{}, b.wrapError(err)
	}
	return domain.MessageRef{ChatRef: chat, MessageID: fmt.Sprintf("%d", sent.MessageID)}, nil
}

func (b *Bot) sendFileThread(ctx context.Context, api *tgbotapi.BotAPI, chat domain.ChatRef, chatID int64, threadID int, file domain.FileAttachment, payload tgbotapi.FileBytes) (domain.MessageRef, error) {
	params := tgbotapi.Params{
		"chat_id":           strconv.FormatInt(chatID, 10),
		"message_thread_id": strconv.Itoa(threadID),
	}
	messageRef := func(resp *tgbotapi.APIResponse) (domain.MessageRef, error) {
		var out struct {
			MessageID int `json:"message_id"`
		}
		if err := json.Unmarshal(resp.Result, &out); err != nil {
			return domain.MessageRef{}, fmt.Errorf("decode telegram file result: %w", err)
		}
		if out.MessageID == 0 {
			return domain.MessageRef{}, errors.New("telegram returned no message_id")
		}
		return domain.MessageRef{ChatRef: chat, MessageID: fmt.Sprintf("%d", out.MessageID)}, nil
	}
	if isTelegramPhoto(file) {
		resp, err := b.rawRequestWithRetry(ctx, api, "sendPhoto", params, []tgbotapi.RequestFile{{Name: "photo", Data: payload}})
		if err == nil {
			return messageRef(resp)
		}
		b.log.Warn("telegram photo send failed; falling back to document", "error", b.wrapError(err))
	}
	resp, err := b.rawRequestWithRetry(ctx, api, "sendDocument", params, []tgbotapi.RequestFile{{Name: "document", Data: payload}})
	if err != nil {
		return domain.MessageRef{}, b.wrapError(err)
	}
	return messageRef(resp)
}

func isTelegramPhoto(file domain.FileAttachment) bool {
	if len(file.Data) == 0 || len(file.Data) > 10<<20 {
		return false
	}
	switch strings.ToLower(filepath.Ext(file.Name)) {
	case ".jpg", ".jpeg", ".png", ".webp":
		return true
	case "":
		mime := strings.ToLower(strings.TrimSpace(strings.Split(file.MIME, ";")[0]))
		return mime == "image/jpeg" || mime == "image/png" || mime == "image/webp"
	default:
		return false
	}
}
