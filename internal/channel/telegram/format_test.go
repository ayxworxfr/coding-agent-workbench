package telegram

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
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

func TestFormatChunksFitsTelegramLimit(t *testing.T) {
	var lines []string
	for i := 0; i < 2000; i++ {
		lines = append(lines, fmt.Sprintf("line %d: 长输出 & <tag> \"quote\" 'single' 用来验证 Telegram 分段。", i))
	}
	msg := domain.Outbound{Title: "⏳ 执行中", Text: strings.Join(lines, "\n"), Markdown: true}
	chunks := formatChunks(msg)
	if len(chunks) < 2 {
		t.Fatalf("expected several chunks, got %d", len(chunks))
	}
	for i, chunk := range chunks {
		if got := visibleUnits(chunk); got > telegramBudget {
			t.Fatalf("chunk %d has %d UTF-16 units", i, got)
		}
		if !balancedHTML(chunk) {
			t.Fatalf("chunk %d has unbalanced tags: %q", i, chunk)
		}
	}
	got := plainText(strings.Join(chunks, ""))
	want := plainText(renderOutbound(msg))
	if got != want {
		t.Fatalf("split lost content: got %d runes, want %d", len([]rune(got)), len([]rune(want)))
	}
}

func TestSplitHTMLKeepsShortMultilineIntact(t *testing.T) {
	chunks := splitHTML("<b>标题</b>\n\n第一行\n第二行", telegramBudget)
	if len(chunks) != 1 {
		t.Fatalf("short multiline text should not be split, got %d chunks: %#v", len(chunks), chunks)
	}
}

func TestFormatChunksKeepsShortTableInOneMessage(t *testing.T) {
	msg := domain.Outbound{
		Title: "✅ DeepSeek Flash · 2% · 会话 <$0.001",
		Text: "会，但集中在 **12 月 6 日傍晚到 7 日凌晨**。\n\n" +
			"| 日期 | 温度 | 降雪 |\n|---|---|---|\n" +
			"| 12-05 今天 | 3–5°C | 基本无雪，局部小雨 |\n" +
			"| 12-06 | 0–4°C | 中午零星小雪，18:00 中雪 43%，21:00 大雪 65% |\n" +
			"| 12-07 | -1–2°C | 凌晨大雪 57%，白天转阴霾 |\n\n" +
			"累计约 **2.4 cm**。",
		Footer: "上下文 12K/1M · 缓存 95% · 本轮 <$0.001 · 用时 13s",
		Final:  true,
	}
	chunks := formatChunks(msg)
	if len(chunks) != 1 {
		t.Fatalf("short table should stay in one message, got %d chunks: %#v", len(chunks), chunks)
	}
	if !strings.Contains(chunks[0], "12-06") || !strings.Contains(chunks[0], "累计约") {
		t.Fatalf("single chunk lost content: %q", chunks[0])
	}
}

func TestInitialRunMessageStaysOneMessage(t *testing.T) {
	chunks := formatChunks(domain.Outbound{
		Title:    "⏳ DeepSeek Flash · 2% · 会话 <$0.001",
		Text:     "已收到，正在处理…",
		Markdown: true,
	})
	if len(chunks) != 1 {
		t.Fatalf("initial run message must stay one message, got %d chunks: %#v", len(chunks), chunks)
	}
}

func TestFormatChunksKeepsCodeFenceBalanced(t *testing.T) {
	body := "```go\n" + strings.Repeat("fmt.Println(\"hello\")\n", 800) + "```"
	msg := domain.Outbound{Title: "✅ 已完成", Text: body, Markdown: true}
	chunks := formatChunks(msg)
	if len(chunks) < 2 {
		t.Fatalf("expected several chunks, got %d", len(chunks))
	}
	for i, chunk := range chunks {
		if !balancedHTML(chunk) {
			t.Fatalf("chunk %d has unbalanced tags: %q", i, chunk)
		}
		if strings.Count(chunk, "<pre") != strings.Count(chunk, "</pre>") {
			t.Fatalf("chunk %d has unbalanced pre tags: %q", i, chunk)
		}
	}
}

func TestFormatChunksCountsUTF16Units(t *testing.T) {
	msg := domain.Outbound{Text: strings.Repeat("😀", 3000), Markdown: true}
	chunks := formatChunks(msg)
	if len(chunks) < 2 {
		t.Fatalf("expected several chunks, got %d", len(chunks))
	}
	for i, chunk := range chunks {
		if got := visibleUnits(chunk); got > telegramBudget {
			t.Fatalf("chunk %d has %d UTF-16 units", i, got)
		}
	}
}

func TestFormatStreamingShowsTail(t *testing.T) {
	text := "START\n" + strings.Repeat("middle line\n", 1000) + "END"
	msg := domain.Outbound{Title: "⏳ 执行中", Text: text, Markdown: true}
	got := formatStreaming(msg)
	if !strings.Contains(got, "END") {
		t.Fatalf("streaming update lost the tail: %q", got)
	}
	if strings.Contains(got, "START") {
		t.Fatalf("streaming update should follow the tail, got the head: %q", got)
	}
	if units := visibleUnits(got); units > telegramMaxUnits {
		t.Fatalf("streaming update has %d UTF-16 units", units)
	}
	if !balancedHTML(got) {
		t.Fatalf("streaming update has unbalanced tags: %q", got)
	}
}

func plainText(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		switch s[i] {
		case '<':
			end := strings.IndexByte(s[i:], '>')
			if end < 0 {
				i++
				continue
			}
			i += end + 1
		case '&':
			end := strings.IndexByte(s[i:], ';')
			if end < 0 {
				b.WriteByte(s[i])
				i++
				continue
			}
			switch s[i : i+end+1] {
			case "&amp;":
				b.WriteByte('&')
			case "&lt;":
				b.WriteByte('<')
			case "&gt;":
				b.WriteByte('>')
			case "&quot;", "&#34;":
				b.WriteByte('"')
			case "&#39;":
				b.WriteByte('\'')
			default:
				b.WriteString(s[i : i+end+1])
			}
			i += end + 1
		default:
			end := strings.IndexAny(s[i:], "<&")
			if end < 0 {
				end = len(s) - i
			}
			b.WriteString(s[i : i+end])
			i += end
		}
	}
	return b.String()
}

func balancedHTML(s string) bool {
	var stack []string
	for i := 0; i < len(s); {
		if s[i] != '<' {
			i++
			continue
		}
		end := strings.IndexByte(s[i:], '>')
		if end < 0 {
			return false
		}
		name, closing := htmlTagName(s[i : i+end+1])
		if name != "" && !htmlVoidTag(name) {
			if closing {
				if len(stack) == 0 || stack[len(stack)-1] != name {
					return false
				}
				stack = stack[:len(stack)-1]
			} else {
				stack = append(stack, name)
			}
		}
		i += end + 1
	}
	return len(stack) == 0
}
