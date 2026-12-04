package telegram

import (
	"fmt"
	"html"
	"regexp"
	"strings"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
	"github.com/ayxworxfr/coding-agent-workbench/internal/render"
)

const maxBodyRunes = 3000

var (
	codeSpanRe    = regexp.MustCompile("`([^`\\n]+)`")
	imageRe       = regexp.MustCompile(`!\[([^\]\n]*)\]\(([^)\s]+)\)`)
	linkRe        = regexp.MustCompile(`\[([^\]\n]+)\]\(([^)\s]+)\)`)
	boldRe        = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
	strikeRe      = regexp.MustCompile(`~~([^~\n]+)~~`)
	italicRe      = regexp.MustCompile(`\*([^*\n]+)\*`)
	headingLine   = regexp.MustCompile(`^\s{0,3}#{1,6}\s+(.*)$`)
	taskItemLine  = regexp.MustCompile(`^(\s*)[-*+]\s+\[([ xX])\]\s+(.*)$`)
	unorderedLine = regexp.MustCompile(`^(\s*)[-*+]\s+(.*)$`)
)

// formatText renders a markdown fragment as Telegram HTML. It is kept as the
// small entry point used by tests and simple notices.
func formatText(s string) string {
	return formatMarkdown(s)
}

func formatMarkdown(s string) string {
	s = truncateRunes(s, maxBodyRunes)
	return strings.TrimSpace(renderMarkdown(s))
}

func formatOutbound(msg domain.Outbound) string {
	var parts []string
	if msg.Title != "" {
		parts = append(parts, "<b>"+html.EscapeString(msg.Title)+"</b>")
	}
	if body := strings.TrimSpace(msg.Text); body != "" {
		if rendered := formatMarkdown(body); rendered != "" {
			parts = append(parts, rendered)
		}
	} else if msg.Title != "" && msg.Approval == nil && msg.Form == nil {
		if msg.Final {
			parts = append(parts, "（本轮没有文本输出）")
		} else {
			parts = append(parts, "正在处理…")
		}
	}
	if len(msg.Tools) > 0 {
		parts = append(parts, toolsHTML(msg.Tools, msg.ToolCount))
	}
	if msg.Approval != nil {
		parts = append(parts, approvalHTML(*msg.Approval))
	}
	if msg.Footer != "" {
		parts = append(parts, "<i>"+html.EscapeString(msg.Footer)+"</i>")
	}
	out := strings.Join(parts, "\n\n")
	if strings.TrimSpace(out) == "" {
		return "（无内容）"
	}
	return out
}

func toolsHTML(tools []domain.ToolView, total int) string {
	var b strings.Builder
	b.WriteString("<b>工具调用</b>")
	if total > 0 {
		fmt.Fprintf(&b, " (%d)", total)
	}
	for _, tool := range tools {
		b.WriteString("\n")
		b.WriteString(render.ToolIcon(tool.Status))
		b.WriteString(" <b>")
		b.WriteString(html.EscapeString(tool.Label))
		b.WriteString("</b>")
		if tool.Summary != "" {
			b.WriteString(" <code>")
			b.WriteString(html.EscapeString(tool.Summary))
			b.WriteString("</code>")
		}
		if tool.Detail != "" {
			b.WriteString(" — ")
			b.WriteString(html.EscapeString(tool.Detail))
		}
	}
	if total > len(tools) {
		fmt.Fprintf(&b, "\n… 另有 %d 次工具调用", total-len(tools))
	}
	return b.String()
}

func approvalHTML(p domain.ApprovalPrompt) string {
	var b strings.Builder
	b.WriteString("工具：<b>")
	b.WriteString(html.EscapeString(render.ToolLabel(p.Tool)))
	b.WriteString("</b>")
	if summary := render.ToolSummary(p.Tool, p.Summary); summary != "" {
		b.WriteString("\n<code>")
		b.WriteString(html.EscapeString(summary))
		b.WriteString("</code>")
	}
	return b.String()
}

func renderMarkdown(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	var b strings.Builder

	inFence := false
	fenceMark := ""
	var table []string
	tableWidth := 0
	flushTable := func() {
		if len(table) == 0 {
			return
		}
		if rendered := renderTable(parseTable(table)); rendered != "" {
			b.WriteString(rendered)
			b.WriteByte('\n')
		}
		table = nil
		tableWidth = 0
	}

	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)

		if inFence {
			if mark := render.FenceMarker(line); mark != "" && mark[0] == fenceMark[0] {
				b.WriteString("</code></pre>\n")
				inFence = false
				fenceMark = ""
				continue
			}
			b.WriteString(html.EscapeString(line))
			b.WriteByte('\n')
			continue
		}

		if mark := render.FenceMarker(line); mark != "" && render.LeadingSpaces(line) <= 3 {
			flushTable()
			lang := codeLanguage(trimmed)
			b.WriteString("<pre><code")
			if lang != "" {
				b.WriteString(` class="language-`)
				b.WriteString(html.EscapeString(lang))
				b.WriteString(`"`)
			}
			b.WriteString(">")
			inFence = true
			fenceMark = mark
			continue
		}

		if len(table) > 0 && !tableLineContinuation(line, tableWidth) {
			flushTable()
		}
		if tableLineStart(lines, i) {
			if len(table) == 0 {
				tableWidth = len(splitTableRow(line))
			}
			table = append(table, line)
			continue
		}
		if len(table) > 0 {
			table = append(table, line)
			continue
		}
		flushTable()

		if strings.HasPrefix(trimmed, ">") {
			var quote []string
			for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), ">") {
				inner := strings.TrimSpace(lines[i])
				inner = strings.TrimSpace(strings.TrimPrefix(inner, ">"))
				quote = append(quote, inner)
				i++
			}
			i--
			b.WriteString("<blockquote>")
			for j, inner := range quote {
				if j > 0 {
					b.WriteByte('\n')
				}
				b.WriteString(inline(inner))
			}
			b.WriteString("</blockquote>\n")
			continue
		}

		if m := headingLine.FindStringSubmatch(line); m != nil {
			b.WriteString("<b>")
			b.WriteString(inline(m[1]))
			b.WriteString("</b>\n")
			continue
		}

		if render.IsHorizontalRule(trimmed) {
			b.WriteString("────────\n")
			continue
		}

		if m := taskItemLine.FindStringSubmatch(line); m != nil {
			box := "☐"
			if strings.EqualFold(m[2], "x") {
				box = "☑"
			}
			b.WriteString(m[1])
			b.WriteString(box)
			b.WriteString(" ")
			b.WriteString(inline(m[3]))
			b.WriteByte('\n')
			continue
		}

		if m := unorderedLine.FindStringSubmatch(line); m != nil {
			b.WriteString(m[1])
			b.WriteString("• ")
			b.WriteString(inline(m[2]))
			b.WriteByte('\n')
			continue
		}

		b.WriteString(inline(line))
		b.WriteByte('\n')
	}

	flushTable()
	if inFence {
		b.WriteString("</code></pre>\n")
	}
	return strings.TrimSpace(b.String())
}

func codeLanguage(trimmed string) string {
	trimmed = strings.TrimLeft(trimmed, "`~")
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return ""
	}
	lang := fields[0]
	var b strings.Builder
	for _, r := range lang {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '+' || r == '#' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func inline(s string) string {
	s = strings.ReplaceAll(s, "\x00", "")
	type token struct {
		key   string
		value string
	}
	var tokens []token
	add := func(value string) string {
		key := fmt.Sprintf("\x00%d\x00", len(tokens))
		tokens = append(tokens, token{key: key, value: value})
		return key
	}

	s = codeSpanRe.ReplaceAllStringFunc(s, func(m string) string {
		return add("<code>" + html.EscapeString(m[1:len(m)-1]) + "</code>")
	})
	s = imageRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := imageRe.FindStringSubmatch(m)
		if sub == nil {
			return m
		}
		alt := strings.TrimSpace(sub[1])
		if alt == "" {
			alt = "图片"
		}
		return add(`🖼 <a href="` + html.EscapeString(sub[2]) + `">` + html.EscapeString(alt) + `</a>`)
	})
	s = linkRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := linkRe.FindStringSubmatch(m)
		if sub == nil {
			return m
		}
		return add(`<a href="` + html.EscapeString(sub[2]) + `">` + html.EscapeString(sub[1]) + `</a>`)
	})

	s = html.EscapeString(s)
	s = boldRe.ReplaceAllString(s, "<b>$1</b>")
	s = strikeRe.ReplaceAllString(s, "<s>$1</s>")
	s = italicRe.ReplaceAllString(s, "<i>$1</i>")

	for _, tok := range tokens {
		s = strings.ReplaceAll(s, tok.key, tok.value)
	}
	return s
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if max <= 0 || len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}
