package service

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
	"github.com/ayxworxfr/coding-agent-workbench/internal/store"
)

const (
	defaultMaxFileBytes = 20 << 20
	maxInboundFiles     = 10
	maxOutgoingFiles    = 10
	uploadSubdir        = ".workbench/uploads"
	sendFileHint        = "如需把工作目录内的文件发送给用户，请单独一行输出 [[send_file:文件路径]]（每行一个文件，路径可相对于工作目录或为绝对路径，不要放在代码块中）。发送前请确认路径真实存在且在工作目录内。"
)

var sendFileDirectiveRe = regexp.MustCompile(`\[\[\s*send_file\s*:\s*([^\]\r\n]+)\]\]`)

type savedFile struct {
	Name string
	Path string
	Size int64
}

func (s *Service) maxFileBytes() int64 {
	if s.cfg.Workbench.MaxFileBytes > 0 {
		return s.cfg.Workbench.MaxFileBytes
	}
	return defaultMaxFileBytes
}

// buildPromptText combines the user's text with the paths of uploaded files
// and the file-send instruction. The instruction is repeated on every prompt
// because Claude Code and OpenCode both need it in their per-turn context.
func buildPromptText(workdir, text string, files []savedFile) string {
	text = strings.TrimSpace(text)
	if text == "" && len(files) > 0 {
		text = "请查看我上传的文件。"
	}
	var b strings.Builder
	b.WriteString(text)
	if len(files) > 0 {
		b.WriteString("\n\n[用户上传的文件]\n")
		for _, f := range files {
			fmt.Fprintf(&b, "- %s: %s (%d bytes)\n", f.Name, f.Path, f.Size)
		}
	}
	b.WriteString("\n\n[文件发送]\n")
	b.WriteString(sendFileHint)
	if wd := strings.TrimSpace(workdir); wd != "" {
		b.WriteString("\n当前工作目录：" + wd)
	}
	return strings.TrimSpace(b.String())
}

// saveInboundFiles downloads the authorized message attachments into a
// per-message directory under the session workdir, so both kernels can read
// them with their normal file tools.
func (s *Service) saveInboundFiles(ctx context.Context, workdir string, files []domain.InboundFile) ([]savedFile, error) {
	if len(files) == 0 {
		return nil, nil
	}
	if len(files) > maxInboundFiles {
		return nil, fmt.Errorf("一次最多接收 %d 个文件", maxInboundFiles)
	}
	root, err := filepath.Abs(workdir)
	if err != nil {
		return nil, fmt.Errorf("工作目录无效: %w", err)
	}
	dir := filepath.Join(root, filepath.FromSlash(uploadSubdir), time.Now().Format("20060102"), uuid.NewString())
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("创建上传目录失败: %w", err)
	}
	saved := make([]savedFile, 0, len(files))
	max := s.maxFileBytes()
	cleanup := func() {
		_ = os.RemoveAll(dir)
	}
	for _, file := range files {
		name := sanitizeFilename(file.Name)
		if file.Size > 0 && file.Size > max {
			cleanup()
			return nil, fmt.Errorf("文件 %s 超过大小限制（上限 %s）", name, formatBytes(max))
		}
		if file.Open == nil {
			cleanup()
			return nil, fmt.Errorf("文件 %s 无法下载", name)
		}
		item, err := writeInboundFile(ctx, file, dir, name, max)
		if err != nil {
			cleanup()
			return nil, err
		}
		saved = append(saved, item)
	}
	return saved, nil
}

func writeInboundFile(ctx context.Context, file domain.InboundFile, dir, name string, max int64) (savedFile, error) {
	rc, err := file.Open(ctx)
	if err != nil {
		return savedFile{}, fmt.Errorf("下载文件 %s 失败: %w", name, err)
	}
	defer rc.Close()

	reader := bufio.NewReaderSize(rc, 64*1024)
	head, _ := reader.Peek(512)
	finalName := name
	if filepath.Ext(finalName) == "" {
		if mimeType := file.MIME; mimeType != "" && !strings.HasPrefix(strings.ToLower(mimeType), "application/octet-stream") {
			if ext := extensionForMIME(mimeType); ext != "" {
				finalName += ext
			}
		}
		if filepath.Ext(finalName) == "" {
			if ext := extensionForMIME(http.DetectContentType(head)); ext != "" {
				finalName += ext
			}
		}
	}

	path := uniquePath(dir, finalName)
	dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return savedFile{}, fmt.Errorf("保存文件 %s 失败: %w", finalName, err)
	}
	n, copyErr := io.Copy(dst, io.LimitReader(reader, max+1))
	closeErr := dst.Close()
	if copyErr != nil {
		_ = os.Remove(path)
		return savedFile{}, fmt.Errorf("保存文件 %s 失败: %w", finalName, copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(path)
		return savedFile{}, fmt.Errorf("保存文件 %s 失败: %w", finalName, closeErr)
	}
	if n > max {
		_ = os.Remove(path)
		return savedFile{}, fmt.Errorf("文件 %s 超过大小限制（上限 %s）", finalName, formatBytes(max))
	}
	return savedFile{Name: finalName, Path: path, Size: n}, nil
}

func formatBytes(n int64) string {
	if n >= 1<<20 && n%(1<<20) == 0 {
		return fmt.Sprintf("%d MB", n>>20)
	}
	if n >= 1024 && n%1024 == 0 {
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d 字节", n)
}

func extensionForMIME(mimeType string) string {
	base := strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0]))
	switch base {
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "application/pdf":
		return ".pdf"
	case "application/zip":
		return ".zip"
	case "audio/ogg", "audio/opus":
		return ".ogg"
	case "audio/mpeg":
		return ".mp3"
	case "video/mp4":
		return ".mp4"
	default:
		return ""
	}
}

func sanitizeFilename(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(name)
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		name = "file"
	}
	return truncateFilename(name, 180)
}

func truncateFilename(name string, max int) string {
	if len(name) <= max {
		return name
	}
	ext := filepath.Ext(name)
	if len(ext) > max/2 {
		ext = ""
	}
	limit := max - len(ext)
	base := strings.TrimSuffix(name, ext)
	var b strings.Builder
	for _, r := range base {
		if b.Len()+utf8.RuneLen(r) > limit {
			break
		}
		b.WriteRune(r)
	}
	if b.Len() == 0 {
		return "file" + ext
	}
	return b.String() + ext
}

func uniquePath(dir, name string) string {
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return path
	}
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for i := 2; ; i++ {
		candidate := filepath.Join(dir, fmt.Sprintf("%s-%d%s", base, i, ext))
		if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate
		}
	}
}

func extractSendFilePaths(text string) []string {
	matches := sendFileDirectiveRe.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(matches))
	paths := make([]string, 0, len(matches))
	for _, match := range matches {
		raw := strings.TrimSpace(match[1])
		raw = strings.Trim(raw, "`\"'")
		raw = strings.TrimSpace(raw)
		if raw == "" || seen[raw] {
			continue
		}
		seen[raw] = true
		paths = append(paths, raw)
	}
	return paths
}

func stripSendFileDirectives(text string) string {
	if !strings.Contains(text, "send_file") {
		return text
	}
	cleaned := sendFileDirectiveRe.ReplaceAllString(text, "")
	for strings.Contains(cleaned, "\n\n\n") {
		cleaned = strings.ReplaceAll(cleaned, "\n\n\n", "\n\n")
	}
	return cleaned
}

func (s *Service) resolveOutgoingFile(workdir, raw string) (domain.FileAttachment, error) {
	max := s.maxFileBytes()
	root, err := filepath.Abs(workdir)
	if err != nil {
		return domain.FileAttachment{}, fmt.Errorf("工作目录无效: %w", err)
	}
	rootResolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return domain.FileAttachment{}, fmt.Errorf("工作目录无效: %w", err)
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsRune(raw, 0) {
		return domain.FileAttachment{}, errors.New("文件路径无效")
	}
	path := raw
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	path = filepath.Clean(path)
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return domain.FileAttachment{}, errors.New("文件不存在")
		}
		return domain.FileAttachment{}, err
	}
	rel, err := filepath.Rel(rootResolved, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return domain.FileAttachment{}, errors.New("只能发送工作目录内的文件")
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return domain.FileAttachment{}, err
	}
	if !info.Mode().IsRegular() {
		return domain.FileAttachment{}, errors.New("不是普通文件")
	}
	if info.Size() > max {
		return domain.FileAttachment{}, fmt.Errorf("文件超过大小限制（上限 %s）", formatBytes(max))
	}
	if info.Size() == 0 {
		return domain.FileAttachment{}, errors.New("文件为空")
	}
	f, err := os.Open(resolved)
	if err != nil {
		return domain.FileAttachment{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return domain.FileAttachment{}, err
	}
	if int64(len(data)) > max {
		return domain.FileAttachment{}, fmt.Errorf("文件超过大小限制（上限 %s）", formatBytes(max))
	}
	return domain.FileAttachment{
		Name: filepath.Base(resolved),
		MIME: http.DetectContentType(data),
		Data: data,
	}, nil
}

type sendFileFailure struct {
	Path string
	Err  string
}

// sendRunFiles delivers files requested by the agent through the same channel
// as the run. Files outside the workdir, oversized files, and unreadable paths
// are reported back to the user instead of failing the run silently.
// allowRetry lets the agent see path-resolution failures and correct them with
// one follow-up turn; upload/channel errors are not retried because the path is
// not the problem.
func (s *Service) sendRunFiles(ctx context.Context, row store.Session, paths []string, allowRetry bool) {
	ch := s.channels[domain.Platform(row.Platform)]
	if ch == nil {
		return
	}
	chat := domain.ChatRef{
		Platform: domain.Platform(row.Platform),
		ChatID:   row.ChatID,
		ThreadID: row.ThreadID,
	}
	if len(paths) > maxOutgoingFiles {
		s.sendFileNotice(ctx, ch, chat, fmt.Sprintf("一次最多发送 %d 个文件，多余文件已忽略。", maxOutgoingFiles))
		paths = paths[:maxOutgoingFiles]
	}
	var failures []sendFileFailure
	for _, raw := range paths {
		if ctx.Err() != nil {
			return
		}
		file, err := s.resolveOutgoingFile(row.Workdir, raw)
		if err != nil {
			s.log.Warn("outgoing file rejected", "session", row.ID, "error", err)
			failures = append(failures, sendFileFailure{Path: raw, Err: err.Error()})
			s.sendFileNotice(ctx, ch, chat, fmt.Sprintf("无法发送文件 %s：%s", oneLine(raw, 120), err.Error()))
			continue
		}
		sendCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		_, err = ch.Send(sendCtx, chat, domain.Outbound{Files: []domain.FileAttachment{file}})
		cancel()
		if err != nil {
			s.log.Warn("send file failed", "session", row.ID, "size", len(file.Data), "error", err)
			s.sendFileNotice(ctx, ch, chat, fmt.Sprintf("发送文件 %s 失败：%s", oneLine(file.Name, 120), err.Error()))
			continue
		}
		s.log.Info("file sent", "session", row.ID, "size", len(file.Data))
	}
	if allowRetry && len(failures) > 0 {
		s.retrySendFiles(ctx, row, failures)
	}
}

func buildSendFileFailurePrompt(workdir string, failures []sendFileFailure) string {
	var b strings.Builder
	b.WriteString("[文件发送失败]\n你上一轮回复里要求发送的文件没有发出去：\n")
	for _, f := range failures {
		fmt.Fprintf(&b, "- %s：%s\n", oneLine(f.Path, 200), oneLine(f.Err, 160))
	}
	fmt.Fprintf(&b, "当前工作目录：%s\n", workdir)
	b.WriteString("请检查文件的实际路径（可以先用工具确认文件是否存在），然后重新在回复中单独一行输出 [[send_file:正确路径]]；已经发送成功的文件不要重复发送。如果文件确实不存在，请简短告诉用户。")
	return b.String()
}

// retrySendFiles starts one follow-up turn so the agent knows its send_file
// paths were rejected and can correct them. It is skipped silently when the
// session is busy or compacting; the user still receives the failure notice.
func (s *Service) retrySendFiles(ctx context.Context, row store.Session, failures []sendFileFailure) {
	prompt := buildSendFileFailurePrompt(row.Workdir, failures)
	in := domain.Inbound{
		Kind:     domain.InboundMessage,
		Platform: domain.Platform(row.Platform),
		UserID:   row.UserID,
		ChatID:   row.ChatID,
		ThreadID: row.ThreadID,
	}
	if err := s.startPrompt(ctx, in, prompt, promptFromSendFileRetry); err != nil {
		s.log.Warn("send-file retry failed", "session", row.ID, "error", err)
	}
}

func (s *Service) sendFileNotice(ctx context.Context, ch domain.Channel, chat domain.ChatRef, text string) {
	if ctx.Err() != nil {
		return
	}
	sendCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := ch.Send(sendCtx, chat, domain.Outbound{
		Title:    "⚠️ 文件发送失败",
		Tone:     domain.ToneWarning,
		Text:     text,
		Markdown: true,
	}); err != nil {
		s.log.Warn("send file notice failed", "platform", chat.Platform, "error", err)
	}
}
