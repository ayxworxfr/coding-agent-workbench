package feishu

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	larkevent "github.com/larksuite/oapi-sdk-go/v3/event"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

type handlerFunc func(context.Context, domain.Inbound) error

func (f handlerFunc) Handle(ctx context.Context, in domain.Inbound) error {
	return f(ctx, in)
}

func formCallbackEvent(messageID string) *callback.CardActionTriggerEvent {
	return &callback.CardActionTriggerEvent{
		EventV2Base: &larkevent.EventV2Base{
			Header: &larkevent.EventHeader{EventID: "evt-1"},
		},
		Event: &callback.CardActionTriggerRequest{
			Operator: &callback.Operator{OpenID: "ou_1"},
			Action: &callback.CallBackAction{Value: map[string]any{
				"f": "form123", "fi": "0", "oi": "1",
			}},
			Context: &callback.Context{OpenMessageID: messageID, OpenChatID: "oc_1"},
		},
	}
}

// TestCardActionCarriesUpdatedCard reproduces the Feishu reset bug: the
// service updates the form card while the callback is being handled. That
// update must be returned in the callback response, because a PATCH sent
// before the response makes the client re-render the original card.
func TestCardActionCarriesUpdatedCard(t *testing.T) {
	bot, err := New("app", "secret", false, slog.Default())
	if err != nil {
		t.Fatal(err)
	}

	ref := domain.MessageRef{
		ChatRef:   domain.ChatRef{Platform: domain.PlatformFeishu, ChatID: "oc_1"},
		MessageID: "om_1",
	}
	var got domain.Inbound
	handler := handlerFunc(func(ctx context.Context, in domain.Inbound) error {
		got = in
		return bot.Update(ctx, ref, domain.Outbound{
			Title: "❓ Questions",
			Form: &domain.FormPrompt{
				ID: "form123",
				Fields: []domain.FormFieldView{{
					Title: "下一步任务",
					Options: []domain.FormOptionView{
						{Label: "审查接口"},
						{Label: "补测试", Selected: true},
					},
				}},
			},
		})
	})

	resp, err := bot.onCardAction(context.Background(), handler, formCallbackEvent("om_1"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != domain.InboundForm || got.Form == nil {
		t.Fatalf("inbound = %+v", got)
	}
	if got.Form.FormID != "form123" || got.Form.FieldIndex != 0 || got.Form.OptionIndex != 1 || got.Form.Action != domain.FormChoose {
		t.Fatalf("form choice = %+v", *got.Form)
	}
	if resp.Toast == nil || resp.Toast.Content != "已选择" || resp.Toast.Type != "success" {
		t.Fatalf("toast = %+v", resp.Toast)
	}
	if resp.Card == nil || resp.Card.Type != "raw" {
		t.Fatalf("response card = %+v", resp.Card)
	}
	raw, ok := resp.Card.Data.(json.RawMessage)
	if !ok {
		t.Fatalf("response card data type = %T", resp.Card.Data)
	}
	card := string(raw)
	for _, want := range []string{`"f":"form123"`, "✅ 补测试", "取消"} {
		if !strings.Contains(card, want) {
			t.Fatalf("response card missing %q: %s", want, card)
		}
	}
	payload, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"card":{"type":"raw","data":{"schema":"2.0"`, `"toast":{"type":"success","content":"已选择"}`} {
		if !strings.Contains(string(payload), want) {
			t.Fatalf("callback response missing %q: %s", want, payload)
		}
	}
}

func TestCardCallbackCaptureMatchesMessage(t *testing.T) {
	state := &cardCallbackState{messageID: "om_1"}
	if state.capture("om_2", "{}") {
		t.Fatal("captured an update for another message")
	}
	if state.updatedCard() != nil {
		t.Fatal("captured card should be empty")
	}
	if !state.capture("om_1", `{"schema":"2.0"}`) {
		t.Fatal("matching update was not captured")
	}
	if card := state.updatedCard(); card == nil || card.Type != "raw" {
		t.Fatalf("updated card = %+v", card)
	}
	empty := &cardCallbackState{}
	if empty.capture("om_1", "{}") {
		t.Fatal("callback without a message id must fall back to PATCH")
	}
}
