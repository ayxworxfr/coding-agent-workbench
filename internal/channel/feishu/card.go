package feishu

import (
	"encoding/json"
	"strings"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

type card struct {
	Schema string     `json:"schema"`
	Config cardConfig `json:"config"`
	Body   cardBody   `json:"body"`
}

type cardConfig struct {
	UpdateMulti bool `json:"update_multi"`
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
	text := truncateUTF8(msg.Text, 12000)
	if strings.TrimSpace(text) == "" {
		text = "（无内容）"
	}
	body := cardBody{Elements: []cardElement{{Tag: "markdown", Content: text}}}
	if msg.Approval != nil {
		body.Elements = append(body.Elements, cardElement{
			Tag:      "column_set",
			FlexMode: "none",
			Columns: []cardColumn{
				buttonColumn("允许一次", "primary", msg.Approval.ID, "once"),
				buttonColumn("总是允许", "default", msg.Approval.ID, "always"),
				buttonColumn("拒绝", "danger", msg.Approval.ID, "reject"),
			},
		})
	}
	raw, err := json.Marshal(card{
		Schema: "2.0",
		Config: cardConfig{UpdateMulti: true},
		Body:   body,
	})
	if err != nil {
		return "", err
	}
	return string(raw), nil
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
