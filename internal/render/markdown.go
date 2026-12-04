package render

import (
	"regexp"
	"strings"
)

var horizontalRuleRe = regexp.MustCompile(`^\s{0,3}(?:(?:\*\s*){3,}|(?:-\s*){3,}|(?:_\s*){3,})$`)

// FenceMarker returns the run of backticks or tildes that opens/closes a
// fenced code block, or "" when the line is not a fence.
func FenceMarker(line string) string {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) < 3 {
		return ""
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return ""
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return ""
	}
	return strings.Repeat(string(ch), n)
}

// LeadingSpaces counts ASCII spaces before the first non-space byte.
func LeadingSpaces(line string) int {
	return len(line) - len(strings.TrimLeft(line, " "))
}

// IsTableLine reports whether a line looks like a pipe-table row.
func IsTableLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	return len(trimmed) > 2 && strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|")
}

// IsHorizontalRule reports whether a line is a Markdown horizontal rule.
func IsHorizontalRule(line string) bool {
	return horizontalRuleRe.MatchString(strings.TrimSpace(line))
}
