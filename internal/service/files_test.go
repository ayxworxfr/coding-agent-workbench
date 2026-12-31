package service

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met before deadline")
}

func TestPromptSavesInboundFiles(t *testing.T) {
	svc, fa, _, ctx := newTestService(t)
	workdir := svc.cfg.Workbench.Workdir
	opened := false
	in := inbound("看看这个")
	in.Files = []domain.InboundFile{{
		Name: "../../报告 final.txt",
		Size: 5,
		Open: func(context.Context) (io.ReadCloser, error) {
			opened = true
			return io.NopCloser(strings.NewReader("hello")), nil
		},
	}}
	if err := svc.Handle(ctx, in); err != nil {
		t.Fatal(err)
	}
	if !opened {
		t.Fatal("uploaded file was not downloaded")
	}
	fa.mu.Lock()
	prompts := append([]string(nil), fa.prompts...)
	fa.mu.Unlock()
	if len(prompts) != 1 {
		t.Fatalf("prompts = %v", prompts)
	}
	prompt := prompts[0]
	for _, want := range []string{
		"看看这个", "[用户上传的文件]", "报告 final.txt",
		filepath.Join(workdir, ".workbench", "uploads"), "[[send_file:",
		"当前工作目录：" + workdir,
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q: %s", want, prompt)
		}
	}
	var savedPath string
	if err := filepath.WalkDir(filepath.Join(workdir, ".workbench"), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			savedPath = path
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if savedPath == "" || !strings.HasSuffix(savedPath, "报告 final.txt") {
		t.Fatalf("saved file = %q", savedPath)
	}
	if !strings.Contains(prompt, savedPath) {
		t.Fatalf("prompt missing saved path %q: %s", savedPath, prompt)
	}
	data, err := os.ReadFile(savedPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "hello" {
		t.Fatalf("saved content = %q", data)
	}
}

func TestPromptWithFileOnlyUsesDefaultTextAndTitle(t *testing.T) {
	svc, fa, _, ctx := newTestService(t)
	in := inbound("")
	in.Files = []domain.InboundFile{{
		Name: "notes.md",
		Size: 2,
		Open: func(context.Context) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("hi")), nil
		},
	}}
	if err := svc.Handle(ctx, in); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	defer fa.mu.Unlock()
	if len(fa.prompts) != 1 || !strings.Contains(fa.prompts[0], "请查看我上传的文件") {
		t.Fatalf("prompts = %v", fa.prompts)
	}
	if len(fa.sessions) != 1 || !strings.Contains(fa.sessions[0], "查看文件 notes.md") {
		t.Fatalf("sessions = %v", fa.sessions)
	}
}

func TestPromptRejectsOversizedInboundFiles(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	svc.cfg.Workbench.MaxFileBytes = 4

	opened := false
	in := inbound("big")
	in.Files = []domain.InboundFile{{
		Name: "big.txt",
		Size: 10,
		Open: func(context.Context) (io.ReadCloser, error) {
			opened = true
			return io.NopCloser(strings.NewReader("0123456789")), nil
		},
	}}
	if err := svc.Handle(ctx, in); err != nil {
		t.Fatal(err)
	}
	if opened {
		t.Fatal("declared oversized file was downloaded")
	}
	if got := fc.lastSent().Text; !strings.Contains(got, "超过大小限制") {
		t.Fatalf("notice = %q", got)
	}

	in = inbound("big stream")
	in.Files = []domain.InboundFile{{
		Name: "stream.txt",
		Open: func(context.Context) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("0123456789")), nil
		},
	}}
	if err := svc.Handle(ctx, in); err != nil {
		t.Fatal(err)
	}
	if got := fc.lastSent().Text; !strings.Contains(got, "超过大小限制") {
		t.Fatalf("notice = %q", got)
	}
	fa.mu.Lock()
	defer fa.mu.Unlock()
	if len(fa.prompts) != 0 {
		t.Fatalf("oversized uploads reached the agent: %v", fa.prompts)
	}
}

func TestUnauthorizedUploadIsNotDownloaded(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	opened := false
	in := inbound("hello")
	in.UserID = "ou_evil"
	in.Files = []domain.InboundFile{{
		Name: "secret.txt",
		Open: func(context.Context) (io.ReadCloser, error) {
			opened = true
			return io.NopCloser(strings.NewReader("secret")), nil
		},
	}}
	if err := svc.Handle(ctx, in); err != nil {
		t.Fatal(err)
	}
	if opened {
		t.Fatal("unauthorized file was downloaded")
	}
	fa.mu.Lock()
	if len(fa.prompts) != 0 {
		t.Fatalf("unauthorized prompt forwarded: %v", fa.prompts)
	}
	fa.mu.Unlock()
	if got := fc.lastSent().Title + fc.lastSent().Text; !strings.Contains(got, "未授权") {
		t.Fatalf("notice = %q", got)
	}
}

func TestAgentCanSendFile(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	workdir := svc.cfg.Workbench.Workdir
	if err := os.WriteFile(filepath.Join(workdir, "report.txt"), []byte("report data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("生成报告")); err != nil {
		t.Fatal(err)
	}
	fa.mu.Lock()
	if len(fa.prompts) != 1 {
		fa.mu.Unlock()
		t.Fatalf("prompts = %v", fa.prompts)
	}
	fa.mu.Unlock()

	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventTextDelta, SessionID: "ses_1",
		Delta: "报告已生成\n[[send_file:report.txt]]",
	})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})

	updated := fc.lastUpdated()
	if strings.Contains(updated, "send_file") || !strings.Contains(updated, "报告已生成") {
		t.Fatalf("visible final text = %q", updated)
	}
	var fileMsg domain.Outbound
	waitUntil(t, func() bool {
		fc.mu.Lock()
		defer fc.mu.Unlock()
		for _, msg := range fc.sent {
			if len(msg.Files) > 0 {
				fileMsg = msg
				return true
			}
		}
		return false
	})
	if len(fileMsg.Files) != 1 {
		t.Fatalf("files = %+v", fileMsg.Files)
	}
	file := fileMsg.Files[0]
	if file.Name != "report.txt" || string(file.Data) != "report data" || file.MIME == "" {
		t.Fatalf("attachment = %+v", file)
	}
}

func TestAgentCannotSendFileOutsideWorkdir(t *testing.T) {
	svc, _, fc, ctx := newTestService(t)
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := svc.Handle(ctx, inbound("发文件")); err != nil {
		t.Fatal(err)
	}
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventTextDelta, SessionID: "ses_1",
		Delta: "[[send_file:" + outside + "]]",
	})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})

	waitUntil(t, func() bool {
		fc.mu.Lock()
		defer fc.mu.Unlock()
		for _, msg := range fc.sent {
			if strings.Contains(msg.Text, "只能发送工作目录内的文件") {
				return true
			}
		}
		return false
	})
	fc.mu.Lock()
	defer fc.mu.Unlock()
	for _, msg := range fc.sent {
		if len(msg.Files) > 0 {
			t.Fatalf("file outside workdir was sent: %+v", msg.Files)
		}
	}
}

func TestSendFileFailureTellsAgentAndRetriesOnce(t *testing.T) {
	svc, fa, fc, ctx := newTestService(t)
	workdir := svc.cfg.Workbench.Workdir
	if err := svc.Handle(ctx, inbound("发文件")); err != nil {
		t.Fatal(err)
	}
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventTextDelta, SessionID: "ses_1",
		Delta: "报告好了\n[[send_file:wrong/report.txt]]",
	})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})

	// The first delivery failure starts one follow-up turn that explains the
	// failure to the agent and includes the real workdir.
	waitUntil(t, func() bool {
		fa.mu.Lock()
		defer fa.mu.Unlock()
		return len(fa.prompts) >= 2
	})
	fa.mu.Lock()
	retryPrompt := fa.prompts[1]
	fa.mu.Unlock()
	for _, want := range []string{
		"文件发送失败", "wrong/report.txt", "文件不存在",
		"当前工作目录：" + workdir, "[[send_file:",
	} {
		if !strings.Contains(retryPrompt, want) {
			t.Fatalf("retry prompt missing %q: %s", want, retryPrompt)
		}
	}

	// A second bad path from the retry turn is reported to the user but does
	// not start another automatic retry.
	svc.handleAgentEvent(ctx, agent.Event{
		Type: agent.EventTextDelta, SessionID: "ses_1",
		Delta: "[[send_file:still/wrong.txt]]",
	})
	svc.handleAgentEvent(ctx, agent.Event{Type: agent.EventIdle, SessionID: "ses_1"})
	waitUntil(t, func() bool {
		fc.mu.Lock()
		defer fc.mu.Unlock()
		notices := 0
		for _, msg := range fc.sent {
			if strings.Contains(msg.Text, "无法发送文件") {
				notices++
			}
		}
		return notices >= 2
	})
	time.Sleep(100 * time.Millisecond)
	fa.mu.Lock()
	if len(fa.prompts) != 2 {
		fa.mu.Unlock()
		t.Fatalf("retry chain did not stop: %d prompts", len(fa.prompts))
	}
	fa.mu.Unlock()
}

func TestResolveOutgoingFileRejectsSymlinkEscape(t *testing.T) {
	svc, _, _, _ := newTestService(t)
	workdir := svc.cfg.Workbench.Workdir
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(workdir, "link.txt")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := svc.resolveOutgoingFile(workdir, "link.txt"); err == nil || !strings.Contains(err.Error(), "只能发送工作目录内的文件") {
		t.Fatalf("symlink escape error = %v", err)
	}
}

func TestSendFileDirectiveParsing(t *testing.T) {
	text := "完成\n[[send_file: `out/a.pdf` ]]\n\n[[send_file:/tmp/b.txt]]\n[[send_file:out/a.pdf]]"
	paths := extractSendFilePaths(text)
	if len(paths) != 2 || paths[0] != "out/a.pdf" || paths[1] != "/tmp/b.txt" {
		t.Fatalf("paths = %+v", paths)
	}
	stripped := stripSendFileDirectives(text)
	if strings.Contains(stripped, "send_file") || !strings.Contains(stripped, "完成") {
		t.Fatalf("stripped = %q", stripped)
	}
	if got := sanitizeFilename("../../a\\b\n.txt"); got != "b.txt" {
		t.Fatalf("sanitized = %q", got)
	}
	if got := sanitizeFilename(".."); got != "file" {
		t.Fatalf("sanitized = %q", got)
	}
}
