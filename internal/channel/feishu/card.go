package feishu

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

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

// maxCardBytes keeps the rendered card below Feishu's message-card payload
// limit. A long answer with many quotes/newlines expands under JSON escaping,
// so the byte cap is enforced on the marshaled card, not only on input runes.
const maxCardBytes = 28 * 1024

func cardJSON(msg domain.Outbound) (string, error) {
	text := strings.TrimSpace(msg.Text)
	if text != "" && msg.Form == nil {
		text = truncateUTF8(text, 12000)
	}
	raw, err := cardJSONWithText(&msg, text)
	if err != nil {
		return "", err
	}
	if len(raw) <= maxCardBytes || text == "" || msg.Form != nil {
		return raw, nil
	}
	// Shrink the markdown body until the card fits while preserving title,
	// tools, footer and interactive sections.
	lo, hi := 0, len(text)
	best := ""
	for lo < hi {
		mid := (lo + hi + 1) / 2
		candidate := prefixUTF8(text, mid)
		trial := msg
		trial.Text = candidate
		trialRaw, err := cardJSONWithText(&trial, candidate)
		if err == nil && len(trialRaw) <= maxCardBytes {
			lo = mid
			best = trialRaw
		} else {
			hi = mid - 1
		}
	}
	if best != "" {
		return best, nil
	}
	// Even an empty body can exceed the limit only if other sections are huge;
	// keep the status header and footer rather than failing the edit/send.
	trial := msg
	trial.Text = "（内容过长，已省略）"
	trial.Tools = nil
	trial.Form = nil
	trial.Approval = nil
	return cardJSONWithText(&trial, trial.Text)
}

func cardJSONWithText(msg *domain.Outbound, text string) (string, error) {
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
	if text != "" && msg.Form == nil {
		elements = append(elements, markdownElement(adaptMarkdown(text)))
	} else if msg.Approval == nil && msg.Form == nil && len(msg.Tools) == 0 {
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
	if msg.Form != nil {
		addSection(formSection(*msg.Form)...)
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
	return actionButtonColumn(label, kind, map[string]string{"a": approvalID, "d": decision})
}

func actionButtonColumn(label, kind string, value map[string]string) cardColumn {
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
				Value: value,
			}},
		}},
	}
}

// formSection renders one full-width row per option. Option labels such as
// "Allow search via Exa, Firecrawl, Parallel, Tavily, TinyFish" do not fit in a
// three-column layout, so each button gets its own row.
func formSection(p domain.FormPrompt) []cardElement {
	var out []cardElement
	for _, field := range p.Fields {
		title := strings.TrimSpace(field.Title)
		if title == "" {
			title = "请选择"
		}
		heading := "**" + escapeText(truncateUTF8(title, 120)) + "**"
		if field.Multiple {
			heading += "（可多选）"
		}
		if field.Description != "" {
			heading += "\n" + escapeText(truncateUTF8(field.Description, 400))
		}
		out = append(out, markdownElement(heading))
		for optionIndex, option := range field.Options {
			label := truncateUTF8(option.Label, 120)
			kind := "default"
			if option.Selected {
				label = "✅ " + label
				kind = "primary"
			}
			value := map[string]string{
				"f":  p.ID,
				"fi": strconv.Itoa(field.Index),
				"oi": strconv.Itoa(optionIndex),
			}
			out = append(out, cardElement{
				Tag:     "column_set",
				Columns: []cardColumn{actionButtonColumn(label, kind, value)},
			})
		}
	}

	actions := make([]cardColumn, 0, 2)
	actions = append(actions, actionButtonColumn("取消", "danger", map[string]string{"f": p.ID, "act": "cancel"}))
	if p.SubmitAllowed {
		submitLabel := p.SubmitLabel
		if submitLabel == "" {
			submitLabel = "提交"
		}
		actions = append(actions, actionButtonColumn(submitLabel, "primary", map[string]string{"f": p.ID, "act": "submit"}))
	}
	out = append(out, cardElement{Tag: "column_set", FlexMode: "bisect", Columns: actions})
	return out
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

func prefixUTF8(s string, max int) string {
	if max >= len(s) {
		return s
	}
	if max <= 0 {
		return ""
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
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
