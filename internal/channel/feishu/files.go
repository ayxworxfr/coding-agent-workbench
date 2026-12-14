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

type feishuPost struct {
	Title     string             `json:"title"`
	Content   [][]feishuPostItem `json:"content"`
	ContentV2 [][]feishuPostItem `json:"content_v2"`
	Files     []feishuPostFile   `json:"files"`
}

type feishuPostItem struct {
	Tag      string `json:"tag"`
	Text     string `json:"text"`
	Href     string `json:"href"`
	UserID   string `json:"user_id"`
	UserName string `json:"user_name"`
	ImageKey string `json:"image_key"`
	FileKey  string `json:"file_key"`
	Language string `json:"language"`
}

type feishuPostFile struct {
	FileKey  string `json:"file_key"`
	FileName string `json:"file_name"`
	IsFolder bool   `json:"is_folder"`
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
	case larkim.MsgTypePost:
		return b.extractPost(messageID, raw)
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

// extractPost handles rich-text post messages. Feishu sends "file + text" and
// multi-file messages as msg_type=post with the text in content/content_v2 and
// the attachments in the top-level files array (plus img/media content tags).
func (b *Bot) extractPost(messageID, raw string) (string, []domain.InboundFile, bool) {
	var post feishuPost
	if err := json.Unmarshal([]byte(raw), &post); err != nil {
		return "", nil, false
	}
	var files []domain.InboundFile
	seen := make(map[string]bool)
	addResource := func(kind, key, name string) {
		key = strings.TrimSpace(key)
		if messageID == "" || key == "" {
			return
		}
		dedupe := kind + ":" + key
		if seen[dedupe] {
			return
		}
		seen[dedupe] = true
		name = strings.TrimSpace(name)
		if name == "" {
			if kind == "image" {
				name = "image"
			} else {
				name = "file"
			}
		}
		files = append(files, b.messageResource(messageID, key, kind, name))
	}

	paragraphs := post.Content
	if hasPostElements(post.ContentV2) {
		paragraphs = post.ContentV2
	}
	lines := make([]string, 0, len(paragraphs)+1)
	if title := strings.TrimSpace(post.Title); title != "" {
		lines = append(lines, title)
	}
	for _, paragraph := range paragraphs {
		var line strings.Builder
		for _, item := range paragraph {
			switch item.Tag {
			case "text", "md":
				line.WriteString(item.Text)
			case "a":
				writePostLink(&line, item.Text, item.Href)
			case "at":
				if item.UserID != "" {
					line.WriteString(item.UserID)
				} else if item.UserName != "" {
					line.WriteString("@")
					line.WriteString(item.UserName)
				}
			case "code_block":
				if item.Text != "" {
					line.WriteString("\n```")
					line.WriteString(item.Language)
					line.WriteString("\n")
					line.WriteString(item.Text)
					line.WriteString("\n```\n")
				}
			case "hr":
				line.WriteString("\n---\n")
			case "img":
				addResource("image", item.ImageKey, "image")
			case "media":
				addResource("file", item.FileKey, "media")
			}
		}
		if text := strings.TrimSpace(line.String()); text != "" {
			lines = append(lines, text)
		}
	}
	for _, file := range post.Files {
		if file.IsFolder {
			continue
		}
		addResource("file", file.FileKey, file.FileName)
	}
	text := strings.Join(lines, "\n")
	if text == "" && len(files) == 0 {
		return "", nil, false
	}
	return text, files, true
}

func hasPostElements(paragraphs [][]feishuPostItem) bool {
	for _, paragraph := range paragraphs {
		if len(paragraph) > 0 {
			return true
		}
	}
	return false
}

func writePostLink(line *strings.Builder, text, href string) {
	switch {
	case text != "" && href != "":
		line.WriteString("[")
		line.WriteString(text)
		line.WriteString("](")
		line.WriteString(href)
		line.WriteString(")")
	case text != "":
		line.WriteString(text)
	case href != "":
		line.WriteString(href)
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
