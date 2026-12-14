package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

type feishuMessageContent struct {
	Text     string `json:"text"`
	FileKey  string `json:"file_key"`
	FileName string `json:"file_name"`
	ImageKey string `json:"image_key"`
}

// extractMessage normalizes text and file/image/audio/media messages into the
// text + lazy attachment form the service consumes.
func (b *Bot) extractMessage(msg *larkim.EventMessage) (string, []domain.InboundFile, bool) {
	if msg == nil || msg.MessageType == nil {
		return "", nil, false
	}
	messageID := ""
	if msg.MessageId != nil {
		messageID = *msg.MessageId
	}
	raw := ""
	if msg.Content != nil {
		raw = *msg.Content
	}
	return b.extractParts(messageID, *msg.MessageType, raw)
}

func (b *Bot) extractParts(messageID, msgType, raw string) (string, []domain.InboundFile, bool) {
	var content feishuMessageContent
	switch msgType {
	case larkim.MsgTypeText:
		if err := json.Unmarshal([]byte(raw), &content); err != nil {
			return "", nil, false
		}
		return content.Text, nil, true
	case larkim.MsgTypeFile, larkim.MsgTypeImage, larkim.MsgTypeAudio, larkim.MsgTypeMedia:
		if err := json.Unmarshal([]byte(raw), &content); err != nil {
			return "", nil, false
		}
		if messageID == "" {
			return "", nil, false
		}
		key, kind, name := "", "", ""
		switch msgType {
		case larkim.MsgTypeImage:
			key = content.ImageKey
			kind = "image"
			name = "image"
		case larkim.MsgTypeFile:
			key = content.FileKey
			kind = "file"
			name = content.FileName
			if name == "" {
				name = "file"
			}
		case larkim.MsgTypeAudio:
			key = content.FileKey
			kind = "file"
			name = "audio"
		case larkim.MsgTypeMedia:
			key = content.FileKey
			kind = "file"
			name = content.FileName
			if name == "" {
				name = "media"
			}
		}
		if key == "" {
			return "", nil, false
		}
		return "", []domain.InboundFile{b.messageResource(messageID, key, kind, name)}, true
	default:
		return "", nil, false
	}
}

// quotedFiles resolves attachments on the message the user quoted/replied to.
// Feishu delivers a reply as a text message carrying only parent_id/root_id;
// the file_key lives in the original message, so it must be fetched by ID.
func (b *Bot) quotedFiles(ctx context.Context, msg *larkim.EventMessage) []domain.InboundFile {
	if msg == nil || msg.ParentId == nil {
		return nil
	}
	parentID := strings.TrimSpace(*msg.ParentId)
	if parentID == "" {
		return nil
	}
	files, err := b.messageFilesByID(ctx, parentID)
	if err != nil {
		b.log.Warn("feishu quoted message lookup failed", "error", err)
	}
	if len(files) > 0 {
		return files
	}
	if msg.RootId == nil {
		return nil
	}
	rootID := strings.TrimSpace(*msg.RootId)
	if rootID == "" || rootID == parentID {
		return nil
	}
	rootFiles, err := b.messageFilesByID(ctx, rootID)
	if err != nil {
		b.log.Warn("feishu quoted root message lookup failed", "error", err)
		return nil
	}
	return rootFiles
}

func (b *Bot) messageFilesByID(ctx context.Context, messageID string) ([]domain.InboundFile, error) {
	if b.api == nil {
		return nil, errors.New("feishu client is not initialized")
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := b.api.Im.Message.Get(lookupCtx,
		larkim.NewGetMessageReqBuilder().MessageId(messageID).Build())
	if err != nil {
		return nil, err
	}
	if !resp.Success() {
		return nil, fmt.Errorf("feishu get message: code=%d msg=%s", resp.Code, resp.Msg)
	}
	if resp.Data == nil {
		return nil, nil
	}
	for _, item := range resp.Data.Items {
		if item == nil || item.MsgType == nil || item.Body == nil || item.Body.Content == nil {
			continue
		}
		id := messageID
		if item.MessageId != nil && *item.MessageId != "" {
			id = *item.MessageId
		}
		_, files, ok := b.extractParts(id, *item.MsgType, *item.Body.Content)
		if ok && len(files) > 0 {
			return files, nil
		}
	}
	return nil, nil
}

// messageResource builds a lazy downloader: no API call happens until the
// service has authorized the sender, and the resource is read at most once.
func (b *Bot) messageResource(messageID, key, kind, name string) domain.InboundFile {
	return domain.InboundFile{
		Name: name,
		Open: func(ctx context.Context) (io.ReadCloser, error) {
			req := larkim.NewGetMessageResourceReqBuilder().
				MessageId(messageID).
				FileKey(key).
				Type(kind).
				Build()
			resp, err := b.api.Im.MessageResource.Get(ctx, req)
			if err != nil {
				return nil, err
			}
			if !resp.Success() {
				return nil, fmt.Errorf("feishu get message resource: code=%d msg=%s", resp.Code, resp.Msg)
			}
			if resp.File == nil {
				return nil, errors.New("feishu returned an empty message resource")
			}
			return io.NopCloser(resp.File), nil
		},
	}
}

func (b *Bot) sendFile(ctx context.Context, chat domain.ChatRef, file domain.FileAttachment) (domain.MessageRef, error) {
	if len(file.Data) == 0 {
		return domain.MessageRef{}, errors.New("feishu: empty file")
	}
	name := strings.TrimSpace(file.Name)
	if name == "" {
		name = "file"
	}
	if isFeishuImage(name, file.MIME, len(file.Data)) {
		if ref, err := b.sendImageMessage(ctx, chat, name, file.Data); err == nil {
			return ref, nil
		} else {
			b.log.Warn("feishu image upload failed; falling back to file", "error", err)
		}
	}
	return b.sendFileMessage(ctx, chat, name, file.Data)
}

func (b *Bot) sendFileMessage(ctx context.Context, chat domain.ChatRef, name string, data []byte) (domain.MessageRef, error) {
	body := larkim.NewCreateFileReqBodyBuilder().
		FileType(feishuFileType(name)).
		FileName(name).
		File(bytes.NewReader(data)).
		Build()
	resp, err := b.api.Im.File.Create(ctx, larkim.NewCreateFileReqBuilder().Body(body).Build())
	if err != nil {
		return domain.MessageRef{}, err
	}
	if !resp.Success() || resp.Data == nil || resp.Data.FileKey == nil || *resp.Data.FileKey == "" {
		return domain.MessageRef{}, fmt.Errorf("feishu upload file: code=%d msg=%s", resp.Code, resp.Msg)
	}
	content, err := json.Marshal(map[string]string{"file_key": *resp.Data.FileKey})
	if err != nil {
		return domain.MessageRef{}, err
	}
	return b.sendRawMessage(ctx, chat, larkim.MsgTypeFile, string(content))
}

func (b *Bot) sendImageMessage(ctx context.Context, chat domain.ChatRef, name string, data []byte) (domain.MessageRef, error) {
	body := larkim.NewCreateImageReqBodyBuilder().
		ImageType("message").
		Image(bytes.NewReader(data)).
		Build()
	resp, err := b.api.Im.Image.Create(ctx, larkim.NewCreateImageReqBuilder().Body(body).Build())
	if err != nil {
		return domain.MessageRef{}, err
	}
	if !resp.Success() || resp.Data == nil || resp.Data.ImageKey == nil || *resp.Data.ImageKey == "" {
		return domain.MessageRef{}, fmt.Errorf("feishu upload image: code=%d msg=%s", resp.Code, resp.Msg)
	}
	content, err := json.Marshal(map[string]string{"image_key": *resp.Data.ImageKey})
	if err != nil {
		return domain.MessageRef{}, err
	}
	return b.sendRawMessage(ctx, chat, larkim.MsgTypeImage, string(content))
}

func isFeishuImage(name, mimeType string, size int) bool {
	if size <= 0 || size > 10<<20 {
		return false
	}
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".jpg", ".jpeg", ".png", ".webp", ".gif", ".bmp", ".ico", ".tiff", ".heic":
		return true
	}
	if ext != "" {
		return false
	}
	mimeType = strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0]))
	switch mimeType {
	case "image/jpeg", "image/png", "image/webp", "image/gif", "image/bmp", "image/tiff", "image/heic":
		return true
	default:
		return false
	}
}

func feishuFileType(name string) string {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")
	switch ext {
	case "opus", "mp4", "pdf":
		return ext
	case "doc", "docx":
		return "doc"
	case "xls", "xlsx":
		return "xls"
	case "ppt", "pptx":
		return "ppt"
	default:
		return "stream"
	}
}
