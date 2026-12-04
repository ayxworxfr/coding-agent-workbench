package feishu

import (
	"regexp"
	"strings"

	"github.com/ayxworxfr/coding-agent-workbench/internal/render"
)

var (
	headingRe  = regexp.MustCompile(`^\s{0,3}(#{1,6})([^#\s].*)$`)
	taskItemRe = regexp.MustCompile(`^(\s*)[-*+]\s+\[([ xX])\]\s+(.*)$`)
	setextH1Re = regexp.MustCompile(`^\s{0,3}=+\s*$`)
)

// adaptMarkdown normalizes common Markdown for Feishu Card 2.0 rich text.
//
// Feishu's renderer is close to CommonMark but differs in practice: horizontal
// rules should be <hr> on their own line, fences must start at line start,
// headings need a space after the hashes, and task-list markers are not
// rendered. Fenced code is left byte-for-byte intact; a streaming, unclosed
// fence is closed so the card does not display a raw ``` line.
func adaptMarkdown(input string) string {
	input = strings.ReplaceAll(input, "\r\n", "\n")
	lines := strings.Split(input, "\n")
	out := make([]string, 0, len(lines)+4)

	inFence := false
	fenceMark := ""
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)

		if inFence {
			if mark := render.FenceMarker(line); mark != "" && mark[0] == fenceMark[0] {
				out = append(out, line)
				inFence = false
				fenceMark = ""
				continue
			}
			out = append(out, line)
			continue
		}

		if mark := render.FenceMarker(line); mark != "" && render.LeadingSpaces(line) <= 3 {
			out = append(out, strings.TrimLeft(line, " "))
			inFence = true
			fenceMark = mark
			continue
		}

		if render.IsHorizontalRule(trimmed) {
			out = ensureBlank(out)
			out = append(out, "<hr>", "")
			continue
		}

		if setextH1Re.MatchString(trimmed) && len(out) > 0 {
			prev := strings.TrimSpace(out[len(out)-1])
			if prev != "" && !strings.HasPrefix(prev, "#") && !strings.HasPrefix(prev, "<") {
				out[len(out)-1] = "# " + prev
			}
			continue
		}

		if m := headingRe.FindStringSubmatch(line); m != nil {
			line = m[1] + " " + m[2]
		}

		if m := taskItemRe.FindStringSubmatch(line); m != nil {
			box := "☐"
			if strings.EqualFold(m[2], "x") {
				box = "☑"
			}
			line = m[1] + "- " + box + " " + m[3]
		}

		if render.IsTableLine(line) {
			if len(out) == 0 || !render.IsTableLine(out[len(out)-1]) {
				out = ensureBlank(out)
			}
			out = append(out, line)
			if i+1 >= len(lines) || !render.IsTableLine(lines[i+1]) {
				out = append(out, "")
			}
			continue
		}

		out = append(out, line)
	}

	if inFence {
		out = append(out, fenceMark)
	}
	return collapseBlank(out)
}

func ensureBlank(lines []string) []string {
	if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) != "" {
		return append(lines, "")
	}
	return lines
}

func collapseBlank(lines []string) string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			if len(out) == 0 || strings.TrimSpace(out[len(out)-1]) == "" {
				continue
			}
			out = append(out, "")
			continue
		}
		out = append(out, line)
	}
	for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
		out = out[:len(out)-1]
	}
	return strings.Join(out, "\n")
}
