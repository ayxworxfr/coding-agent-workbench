package telegram

import (
	"strings"
	"testing"
)

func TestFormatTextEscapesHTML(t *testing.T) {
	got := formatText("<b>hi & bye</b>")
	if !strings.Contains(got, "&lt;b&gt;") || !strings.Contains(got, "&amp;") {
		t.Fatalf("not escaped: %q", got)
	}
}

func TestFormatMarkdown(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"heading", "# 结果", []string{"<b>结果</b>"}},
		{"rule", "a\n\n---\n\nb", []string{"────────"}},
		{"bold and italic", "**粗体** 和 *斜体*", []string{"<b>粗体</b>", "<i>斜体</i>"}},
		{"inline code", "执行 `go test`", []string{"<code>go test</code>"}},
		{"link", "[飞书](https://open.feishu.cn)", []string{`<a href="https://open.feishu.cn">飞书</a>`}},
		{"fence", "```go\nfmt.Println(\"<x>\")\n```", []string{`<pre><code class="language-go">`, "&lt;x&gt;", "</code></pre>"}},
		{"unclosed fence", "```go\nfmt.Println", []string{"</code></pre>"}},
		{"task", "- [x] 完成\n- [ ] 未完成", []string{"☑ 完成", "☐ 未完成"}},
		{"table", "| a | b |\n|---|---|\n| 1 | 2 |", []string{"<pre>", "| 1 | 2 |", "</pre>"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := formatText(tc.in)
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Fatalf("formatText(%q) = %q, want substring %q", tc.in, got, want)
				}
			}
		})
	}
}
