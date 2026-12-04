package render

import (
	"testing"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

func TestToolLabel(t *testing.T) {
	cases := map[string]string{
		"bash":     "运行命令",
		"Read":     "读取文件",
		"edit":     "修改文件",
		"webfetch": "抓取网页",
		"unknown":  "unknown",
		"":         "工具",
	}
	for in, want := range cases {
		if got := ToolLabel(in); got != want {
			t.Fatalf("ToolLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestToolIcon(t *testing.T) {
	cases := map[domain.ToolStatus]string{
		domain.ToolDone:    "✅",
		domain.ToolFailed:  "❌",
		domain.ToolWaiting: "🔐",
		domain.ToolDenied:  "🚫",
		domain.ToolRunning: "⏳",
	}
	for status, want := range cases {
		if got := ToolIcon(status); got != want {
			t.Fatalf("ToolIcon(%q) = %q, want %q", status, got, want)
		}
	}
}

func TestToolSummary(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"bash", `{"command":"go test ./..."}`, "go test ./..."},
		{"read", `{"filePath":"/tmp/a b.go"}`, "/tmp/a b.go"},
		{"grep", `{"pattern":"TODO","path":"internal"}`, "TODO"},
		{"webfetch", `{"url":"https://example.com/a?b=1"}`, "https://example.com/a?b=1"},
		{"bash", "`ls`\n-la", "'ls' -la"},
		{"todowrite", `{"todos":[{},{}]}`, "更新 2 项待办"},
		{"bash", `{"command":"echo ` + "`x`" + `"}`, "echo 'x'"},
	}
	for _, tc := range cases {
		if got := ToolSummary(tc.name, tc.raw); got != tc.want {
			t.Fatalf("ToolSummary(%q, %q) = %q, want %q", tc.name, tc.raw, got, tc.want)
		}
	}
}
