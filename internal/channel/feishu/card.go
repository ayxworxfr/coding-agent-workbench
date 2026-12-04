package feishu

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
	"github.com/ayxworxfr/coding-agent-workbench/internal/render"
)

type card struct {
	Schema string      `json:"schema"`
	Config cardConfig  `json:"config"`
	Header *cardHeader `json:"header,omitempty"`
	Body   cardBody    `json:"body"`
}

type cardConfig struct {
	UpdateMulti bool `json:"update_multi"`
}

type cardHeader struct {
	Template string    `json:"template,omitempty"`
	Title    *cardText `json:"title,omitempty"`
}

type cardBody struct {
	Elements []cardElement `json:"elements"`
}

type cardElement struct {
	Tag       string        `json:"tag"`
	Content   string        `json:"content,omitempty"`
	Text      *cardText     `json:"text,omitempty"`
	Type      string        `json:"type,omitempty"`
	Behaviors []cardAction  `json:"behaviors,omitempty"`
	Columns   []cardColumn  `json:"columns,omitempty"`
	FlexMode  string        `json:"flex_mode,omitempty"`
	Elements  []cardElement `json:"elements,omitempty"`
}

type cardText struct {
	Tag     string `json:"tag"`
	Content string `json:"content"`
}

type cardAction struct {
	Type  string            `json:"type"`
	Value map[string]string `json:"value"`
}

type cardColumn struct {
	Tag      string        `json:"tag"`
	Width    string        `json:"width"`
	Weight   int           `json:"weight,omitempty"`
	Elements []cardElement `json:"elements"`
}

func cardJSON(msg domain.Outbound) (string, error) {
	c := card{
		Schema: "2.0",
		Config: cardConfig{UpdateMulti: true},
	}
	if msg.Title != "" {
		c.Header = &cardHeader{
			Template: toneColor(msg.Tone),
			Title:    &cardText{Tag: "plain_text", Content: msg.Title},
		}
	}

	var elements []cardElement
	text := strings.TrimSpace(msg.Text)
	if text != "" {
		elements = append(elements, markdownElement(adaptMarkdown(truncateUTF8(text, 12000))))
	} else if msg.Approval == nil && len(msg.Tools) == 0 {
		switch {
		case msg.Title != "" && msg.Final:
			elements = append(elements, markdownElement("（本轮没有文本输出）"))
		case msg.Title != "":
			elements = append(elements, markdownElement("正在处理…"))
		}
	}

	addSection := func(extra ...cardElement) {
		if len(elements) > 0 {
			elements = append(elements, cardElement{Tag: "hr"})
		}
		elements = append(elements, extra...)
	}

	if len(msg.Tools) > 0 {
		addSection(markdownElement(toolsMarkdown(msg.Tools, msg.ToolCount)))
	}
	if msg.Approval != nil {
		addSection(markdownElement(approvalMarkdown(*msg.Approval)))
		elements = append(elements, approvalButtons(msg.Approval.ID))
	}
	if msg.Footer != "" {
		elements = append(elements, noteElement(msg.Footer))
	}

	if len(elements) == 0 {
		elements = append(elements, markdownElement("（无内容）"))
	}
	c.Body = cardBody{Elements: elements}

	raw, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func markdownElement(content string) cardElement {
	return cardElement{Tag: "markdown", Content: content}
}

func noteElement(content string) cardElement {
	return cardElement{
		Tag:  "div",
		Text: &cardText{Tag: "lark_md", Content: "*" + escapeText(content) + "*"},
	}
}

func approvalButtons(approvalID string) cardElement {
	return cardElement{
		Tag:      "column_set",
		FlexMode: "bisect",
		Columns: []cardColumn{
			buttonColumn("允许一次", "primary", approvalID, "once"),
			buttonColumn("总是允许", "default", approvalID, "always"),
			buttonColumn("拒绝", "danger", approvalID, "reject"),
		},
	}
}

func buttonColumn(label, kind, approvalID, decision string) cardColumn {
	return cardColumn{
		Tag:    "column",
		Width:  "weighted",
		Weight: 1,
		Elements: []cardElement{{
			Tag:  "button",
			Text: &cardText{Tag: "plain_text", Content: label},
			Type: kind,
			Behaviors: []cardAction{{
				Type:  "callback",
				Value: map[string]string{"a": approvalID, "d": decision},
			}},
		}},
	}
}

func toolsMarkdown(tools []domain.ToolView, total int) string {
	var b strings.Builder
	b.WriteString("**工具调用**")
	if total > 0 {
		fmt.Fprintf(&b, " · %d", total)
	}
	for _, tool := range tools {
		b.WriteString("\n")
		b.WriteString(render.ToolIcon(tool.Status))
		b.WriteString(" **")
		b.WriteString(escapeText(tool.Label))
		b.WriteString("**")
		if tool.Summary != "" {
			b.WriteString(" `")
			b.WriteString(escapeCode(tool.Summary))
			b.WriteString("`")
		}
		if tool.Detail != "" {
			b.WriteString(" — `")
			b.WriteString(escapeCode(tool.Detail))
			b.WriteString("`")
		}
	}
	if total > len(tools) {
		fmt.Fprintf(&b, "\n… 另有 %d 次工具调用", total-len(tools))
	}
	return b.String()
}

func approvalMarkdown(p domain.ApprovalPrompt) string {
	var b strings.Builder
	b.WriteString("**工具** · ")
	b.WriteString(escapeText(render.ToolLabel(p.Tool)))
	if summary := render.ToolSummary(p.Tool, p.Summary); summary != "" {
		b.WriteString("\n`")
		b.WriteString(escapeCode(summary))
		b.WriteString("`")
	}
	return b.String()
}

func toneColor(tone domain.Tone) string {
	switch tone {
	case domain.ToneSuccess:
		return "green"
	case domain.ToneWarning:
		return "orange"
	case domain.ToneError:
		return "red"
	case domain.ToneMuted:
		return "grey"
	default:
		return "blue"
	}
}

func escapeCode(s string) string {
	s = strings.ReplaceAll(s, "`", "'")
	return strings.Join(strings.Fields(s), " ")
}

func escapeText(s string) string {
	s = strings.NewReplacer(
		"*", "＊",
		"_", "＿",
		"~", "～",
		"`", "'",
	).Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

func truncateUTF8(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}
