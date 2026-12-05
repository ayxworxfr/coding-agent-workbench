package telegram

import (
	"fmt"
	"html"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
	"github.com/ayxworxfr/coding-agent-workbench/internal/render"
)

const (
	// Telegram counts a message's text in UTF-16 code units after entity
	// parsing and rejects anything over 4096. The budget leaves headroom for
	// the streaming ellipsis and for parser quirks.
	telegramMaxUnits = 4096
	telegramBudget   = 3900
)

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
	return strings.TrimSpace(renderMarkdown(s))
}

// renderOutbound builds the complete HTML message. It is not truncated here:
// formatChunks splits it into Telegram-sized messages and formatStreaming picks
// a tail for in-progress updates.
func renderOutbound(msg domain.Outbound) string {
	var parts []string
	if msg.Title != "" {
		parts = append(parts, titleHTML(msg.Title))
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

func titleHTML(title string) string {
	return "<b>" + html.EscapeString(title) + "</b>"
}

// formatChunks renders msg and splits it into messages whose visible text fits
// Telegram's limit. Every chunk is valid standalone HTML with balanced tags.
func formatChunks(msg domain.Outbound) []string {
	chunks := splitHTML(renderOutbound(msg), telegramBudget)
	if len(chunks) == 0 {
		return []string{"（无内容）"}
	}
	return chunks
}

// formatStreaming renders an update for a run that is still executing. Once
// the output no longer fits one message, show the title plus the tail so the
// user keeps seeing new content while it streams. The final update sends the
// full answer in chunks instead.
func formatStreaming(msg domain.Outbound) string {
	return streamingText(renderOutbound(msg), msg.Title)
}

func streamingText(rendered, title string) string {
	chunks := splitHTML(rendered, telegramBudget)
	if len(chunks) <= 1 {
		if len(chunks) == 0 {
			return "（无内容）"
		}
		return chunks[0]
	}
	titleTag := ""
	if strings.TrimSpace(title) != "" {
		titleTag = titleHTML(title)
	}
	reserve := visibleUnits(titleTag) + 4 // title plus "\n…\n"
	budget := telegramBudget - reserve
	if budget < 256 {
		budget = 256
	}
	tail := splitHTML(rendered, budget)
	if len(tail) == 0 {
		return chunks[0]
	}
	return titleTag + "\n…\n" + tail[len(tail)-1]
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

// splitHTML splits rendered Telegram HTML at visible-text boundaries. Open
// tags are closed at the end of a chunk and reopened at the start of the next,
// so a code fence or bold run can span messages without producing invalid
// HTML. Tags and entities are never cut in half.
func splitHTML(s string, budget int) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	if budget <= 0 {
		budget = telegramBudget
	}
	var (
		chunks  []string
		cur     strings.Builder
		visible int
		open    []htmlFrame
	)
	closeOpen := func() {
		for i := len(open) - 1; i >= 0; i-- {
			cur.WriteString("</")
			cur.WriteString(open[i].name)
			cur.WriteString(">")
		}
	}
	reopen := func() {
		for _, frame := range open {
			cur.WriteString(frame.raw)
		}
	}
	flush := func() {
		if cur.Len() == 0 || visible == 0 {
			return
		}
		closeOpen()
		chunks = append(chunks, cur.String())
		cur.Reset()
		visible = 0
		reopen()
	}

	for i := 0; i < len(s); {
		switch s[i] {
		case '<':
			end := strings.IndexByte(s[i:], '>')
			if end < 0 {
				// Malformed tail; keep the byte rather than dropping content.
				if visible+1 > budget {
					flush()
				}
				cur.WriteByte(s[i])
				visible++
				i++
				continue
			}
			tag := s[i : i+end+1]
			open = updateHTMLStack(open, tag)
			cur.WriteString(tag)
			i += end + 1
		case '&':
			end := strings.IndexByte(s[i:], ';')
			if end < 0 || end > 12 {
				if visible+1 > budget {
					flush()
				}
				cur.WriteByte('&')
				visible++
				i++
				continue
			}
			if visible+1 > budget {
				flush()
			}
			cur.WriteString(s[i : i+end+1])
			visible++
			i += end + 1
		default:
			end := strings.IndexAny(s[i:], "<&")
			if end < 0 {
				end = len(s) - i
			}
			text := s[i : i+end]
			i += end
			for text != "" {
				room := budget - visible
				if room <= 0 {
					flush()
					room = budget
				}
				piece, rest := cutHTMLText(text, room)
				cur.WriteString(piece)
				visible += utf16Units(piece)
				text = rest
				if text != "" {
					flush()
				}
			}
		}
	}
	if cur.Len() > 0 && visible > 0 {
		closeOpen()
		chunks = append(chunks, cur.String())
	}
	return chunks
}

type htmlFrame struct {
	raw  string
	name string
}

func updateHTMLStack(stack []htmlFrame, tag string) []htmlFrame {
	name, closing := htmlTagName(tag)
	if name == "" {
		return stack
	}
	if closing {
		for i := len(stack) - 1; i >= 0; i-- {
			if stack[i].name == name {
				return stack[:i]
			}
		}
		return stack
	}
	if htmlVoidTag(name) {
		return stack
	}
	return append(stack, htmlFrame{raw: tag, name: name})
}

func htmlTagName(tag string) (string, bool) {
	body := strings.TrimPrefix(tag, "<")
	closing := strings.HasPrefix(body, "/")
	body = strings.TrimPrefix(body, "/")
	body = strings.TrimSuffix(body, ">")
	body = strings.TrimSpace(body)
	if i := strings.IndexAny(body, " \t\r\n"); i >= 0 {
		body = body[:i]
	}
	if body == "" || strings.HasPrefix(body, "!") {
		return "", closing
	}
	return strings.ToLower(body), closing
}

func htmlVoidTag(name string) bool {
	switch name {
	case "br", "hr", "img":
		return true
	default:
		return false
	}
}

// cutHTMLText returns the longest prefix of text that fits in room UTF-16
// units. It prefers a trailing newline when one is close to the limit and
// always makes progress, even when a single rune is wider than the room.
func cutHTMLText(text string, room int) (string, string) {
	units := 0
	cut := 0
	breakCut, breakUnits := 0, 0
	for i, r := range text {
		width := 1
		if r > 0xFFFF {
			width = 2
		}
		if units+width > room {
			break
		}
		units += width
		cut = i + utf8.RuneLen(r)
		if r == '\n' {
			breakCut, breakUnits = cut, units
		}
	}
	if cut == 0 {
		_, size := utf8.DecodeRuneInString(text)
		return text[:size], text[size:]
	}
	// Only trade the hard cut for a newline when the text does not fit; doing
	// this for text that already fits would flush every short multi-line
	// message at its last newline.
	if cut < len(text) && breakCut > 0 && breakCut < len(text) && units-breakUnits <= 300 {
		cut = breakCut
	}
	return text[:cut], text[cut:]
}

func utf16Units(s string) int {
	units := 0
	for _, r := range s {
		if r > 0xFFFF {
			units += 2
		} else {
			units++
		}
	}
	return units
}

// visibleUnits counts what Telegram measures: text after entity parsing, in
// UTF-16 code units. Tags are ignored.
func visibleUnits(s string) int {
	units := 0
	for i := 0; i < len(s); {
		switch s[i] {
		case '<':
			end := strings.IndexByte(s[i:], '>')
			if end < 0 {
				units++
				i++
				continue
			}
			i += end + 1
		case '&':
			end := strings.IndexByte(s[i:], ';')
			if end < 0 || end > 12 {
				units++
				i++
				continue
			}
			units++
			i += end + 1
		default:
			end := strings.IndexAny(s[i:], "<&")
			if end < 0 {
				end = len(s) - i
			}
			units += utf16Units(s[i : i+end])
			i += end
		}
	}
	return units
}
