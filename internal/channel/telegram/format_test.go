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

func TestFormatTableDoesNotLookLikeCode(t *testing.T) {
	got := formatText("| 名称 | 状态 |\n| --- | --- |\n| 构建 | 成功 |")
	if strings.Contains(got, "<pre>") || strings.Contains(got, "<code>") {
		t.Fatalf("table should not render as a code block: %q", got)
	}
	if strings.Contains(got, "---") {
		t.Fatalf("separator row leaked into output: %q", got)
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
		{"image", "![示例](https://example.com/pic.png)", []string{`🖼 <a href="https://example.com/pic.png">示例</a>`}},
		{"fence", "```go\nfmt.Println(\"<x>\")\n```", []string{`<pre><code class="language-go">`, "&lt;x&gt;", "</code></pre>"}},
		{"unclosed fence", "```go\nfmt.Println", []string{"</code></pre>"}},
		{"task", "- [x] 完成\n- [ ] 未完成", []string{"☑ 完成", "☐ 未完成"}},
		{"table", "| 名称 | 状态 |\n|---|---|\n| 构建 | 成功 |", []string{"<b>名称 · 状态</b>", "• <b>构建</b>：成功"}},
		{"wide table", "| a | b | c |\n|---|---|---|\n| 1 | 2 | 3 |", []string{"<b>a · b · c</b>", "• <b>1</b> ｜ b：2 ｜ c：3"}},
		{"wide table repeats headers", "| 字段 | 类型 | 必填 |\n|---|---|---|\n| name | string | 是 |", []string{"• <b>name</b> ｜ 类型：string ｜ 必填：是"}},
		{"five column table", "| 字段 | 类型 | 必填 | 默认值 | 说明 |\n|---|---|---|---|---|\n| name | string | 是 | 无 | 会话名称 |", []string{"<b>字段 · 类型 · 必填 · 默认值 · 说明</b>", "• <b>name</b> ｜ 类型：string ｜ 必填：是 ｜ 默认值：无 ｜ 说明：会话名称"}},
		{"table without outer pipes", "名称 | 状态\n--- | ---\n构建 | 成功", []string{"<b>名称 · 状态</b>", "• <b>构建</b>：成功"}},
		{"table with code span", "| `a|b` | c |\n|---|---|\n| x | y |", []string{"<b><code>a|b</code> · c</b>"}},
		{"table escaped pipe", "| a\\|b | c |\n|---|---|\n| x | y |", []string{"<b>a|b · c</b>"}},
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
