package telegram

import (
	"strings"

	"github.com/ayxworxfr/coding-agent-workbench/internal/render"
)

// mdTable is a parsed Markdown pipe table. Telegram has no table entity, so a
// table is rendered as a bold header plus one bullet per row. Rendering it in
// <pre> kept the columns aligned but made it look like a code block.
type mdTable struct {
	header []string
	rows   [][]string
}

// tableLineStart reports whether lines[i] begins a table. A table may omit the
// outer pipes, in which case the separator row on the next line is the signal.
func tableLineStart(lines []string, i int) bool {
	line := lines[i]
	if render.IsTableLine(line) {
		return true
	}
	trimmed := strings.TrimSpace(line)
	if !strings.Contains(trimmed, "|") || strings.HasPrefix(trimmed, ">") {
		return false
	}
	return i+1 < len(lines) && isTableSeparator(splitTableRow(lines[i+1]))
}

// tableLineContinuation reports whether line belongs to the table being
// collected. Rows whose outer pipes are omitted must keep the header width.
func tableLineContinuation(line string, width int) bool {
	if render.IsTableLine(line) {
		return true
	}
	if !strings.Contains(line, "|") {
		return false
	}
	cells := splitTableRow(line)
	if len(cells) < 2 {
		return false
	}
	return width <= 0 || len(cells) == width
}

func parseTable(lines []string) mdTable {
	sep := -1
	for i, line := range lines {
		if isTableSeparator(splitTableRow(line)) {
			sep = i
			break
		}
	}

	var t mdTable
	switch {
	case sep == 0:
		// A separator without a header is malformed, but keep the data.
		for _, line := range lines[1:] {
			t.rows = append(t.rows, splitTableRow(line))
		}
	case sep > 0:
		t.header = splitTableRow(lines[0])
		for _, line := range lines[1:sep] {
			t.rows = append(t.rows, splitTableRow(line))
		}
		for _, line := range lines[sep+1:] {
			t.rows = append(t.rows, splitTableRow(line))
		}
	default:
		for _, line := range lines {
			t.rows = append(t.rows, splitTableRow(line))
		}
	}
	return t
}

func isTableSeparator(cells []string) bool {
	if len(cells) == 0 {
		return false
	}
	for _, cell := range cells {
		cell = strings.TrimSpace(cell)
		if cell == "" {
			return false
		}
		cell = strings.TrimPrefix(cell, ":")
		cell = strings.TrimSuffix(cell, ":")
		if len(cell) < 3 || strings.Trim(cell, "-") != "" {
			return false
		}
	}
	return true
}

// splitTableRow splits a pipe row without breaking escaped pipes or pipes
// inside inline code spans.
func splitTableRow(line string) []string {
	s := strings.TrimSpace(line)
	s = trimOuterPipe(s, true)
	s = trimOuterPipe(s, false)
	if s == "" {
		return nil
	}

	var cells []string
	var cur strings.Builder
	inCode := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s) && s[i+1] == '|':
			cur.WriteByte('|')
			i++
		case c == '`':
			inCode = !inCode
			cur.WriteByte(c)
		case c == '|' && !inCode:
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	cells = append(cells, strings.TrimSpace(cur.String()))
	return cells
}

func trimOuterPipe(s string, leading bool) string {
	if leading {
		if strings.HasPrefix(s, "|") {
			return strings.TrimSpace(s[1:])
		}
		return s
	}
	if strings.HasSuffix(s, "|") && !strings.HasSuffix(s, "\\|") {
		return strings.TrimSpace(s[:len(s)-1])
	}
	return s
}

func renderTable(t mdTable) string {
	var b strings.Builder
	if len(t.header) > 0 {
		b.WriteString("<b>")
		b.WriteString(tableCells(t.header))
		b.WriteString("</b>\n")
	}
	for _, row := range t.rows {
		line := tableRow(row, t.header)
		if line == "" {
			continue
		}
		b.WriteString("• ")
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

func tableCells(cells []string) string {
	parts := make([]string, 0, len(cells))
	for _, cell := range cells {
		if strings.TrimSpace(cell) == "" {
			continue
		}
		parts = append(parts, inline(cell))
	}
	if len(parts) == 0 {
		return "—"
	}
	return strings.Join(parts, " · ")
}

// tableRow renders one row. Two-column rows read best as "key：value". Wider
// rows repeat the header labels so a cell stays attached to its column when
// the mobile client wraps the line.
func tableRow(row, header []string) string {
	cells := make([]string, 0, len(row))
	for _, cell := range row {
		cells = append(cells, strings.TrimSpace(cell))
	}
	if len(cells) == 2 && cells[0] != "" && cells[1] != "" {
		return "<b>" + inline(cells[0]) + "</b>：" + inline(cells[1])
	}

	if len(cells) >= 3 && len(header) >= len(cells) {
		parts := make([]string, 0, len(cells))
		parts = append(parts, "<b>"+inline(cells[0])+"</b>")
		for i := 1; i < len(cells); i++ {
			if cells[i] == "" {
				continue
			}
			label := strings.TrimSpace(header[i])
			if label == "" {
				parts = append(parts, inline(cells[i]))
				continue
			}
			parts = append(parts, inline(label)+"："+inline(cells[i]))
		}
		return strings.Join(parts, " ｜ ")
	}

	parts := make([]string, 0, len(cells))
	for _, cell := range cells {
		if cell == "" {
			continue
		}
		parts = append(parts, inline(cell))
	}
	if len(parts) == 0 {
		return ""
	}
	if len(parts) > 1 {
		parts[0] = "<b>" + parts[0] + "</b>"
	}
	return strings.Join(parts, " · ")
}
