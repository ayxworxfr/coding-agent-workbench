package opencode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
)

func TestV2ClientLifecycle(t *testing.T) {
	var created, prompted, interrupted, replied, formReplied bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/global/health":
			http.NotFound(w, r)
		case r.URL.Path == "/api/info":
			writeTestJSON(w, map[string]any{"version": "2.4.4"})
		case r.URL.Path == "/api/session" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["title"] != "test" {
				t.Errorf("title = %v", body["title"])
			}
			model, _ := body["model"].(map[string]any)
			if model["id"] != "deepseek-flash" || model["providerID"] != "deepseek" {
				t.Errorf("model = %v", body["model"])
			}
			created = true
			writeTestJSON(w, map[string]any{"data": map[string]any{
				"id": "ses_1", "title": "test", "location": map[string]any{"directory": "/work"},
			}})
		case r.URL.Path == "/api/session/ses_1/prompt" && r.Method == http.MethodPost:
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["text"] != "hi" {
				t.Errorf("text = %q", body["text"])
			}
			prompted = true
			writeTestJSON(w, map[string]any{"data": map[string]any{"id": "msg_1"}})
		case r.URL.Path == "/api/session/ses_1/interrupt" && r.Method == http.MethodPost:
			interrupted = true
			writeTestJSON(w, map[string]any{"data": true})
		case r.URL.Path == "/api/session/ses_1/message":
			writeTestJSON(w, map[string]any{"data": []map[string]any{
				{"type": "user", "text": "hi"},
				{"type": "assistant", "content": []map[string]any{
					{"type": "reasoning", "text": "thinking"},
					{"type": "text", "text": "hello"},
				}},
			}})
		case r.URL.Path == "/api/session/ses_1/form" && r.Method == http.MethodGet:
			writeTestJSON(w, map[string]any{"data": []map[string]any{{
				"id": "form_1", "sessionID": "ses_1", "title": "Questions",
				"fields": []map[string]any{{
					"key": "q0", "type": "string", "required": true,
					"options": []map[string]any{{"value": "allow", "label": "Allow"}},
				}},
			}}})
		case r.URL.Path == "/api/session/ses_1/form/form_1" && r.Method == http.MethodDelete:
			writeTestJSON(w, map[string]any{"data": true})
		case r.URL.Path == "/api/session/ses_1/form/form_1/reply" && r.Method == http.MethodPost:
			var body struct {
				Answer map[string]any `json:"answer"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Answer["choice"] != "allow" {
				t.Errorf("answer = %v", body.Answer)
			}
			formReplied = true
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/api/session/ses_1/permission/per_1/reply" && r.Method == http.MethodPost:
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["decision"] != "once" {
				t.Errorf("decision = %q", body["decision"])
			}
			replied = true
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/api/model":
			writeTestJSON(w, map[string]any{"data": []map[string]any{{
				"id": "deepseek-flash", "modelID": "deepseek-flash",
				"providerID": "deepseek", "name": "DeepSeek Flash", "enabled": true,
			}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := New(Config{BaseURL: srv.URL, Provider: "deepseek", Model: "deepseek/deepseek-flash", RequestTimeout: 5 * time.Second})
	ctx := context.Background()
	version, err := c.Health(ctx)
	if err != nil || version != "2.4.4" {
		t.Fatalf("health: version=%q err=%v", version, err)
	}
	session, err := c.CreateSession(ctx, "test", "/work")
	if err != nil || session.ID != "ses_1" || !created {
		t.Fatalf("create session: %+v err=%v", session, err)
	}
	if err := c.Prompt(ctx, "ses_1", "hi"); err != nil || !prompted {
		t.Fatalf("prompt: %v", err)
	}
	if err := c.Abort(ctx, "ses_1"); err != nil || !interrupted {
		t.Fatalf("abort: %v", err)
	}
	if err := c.ReplyForm(ctx, "ses_1", "form_1", map[string]any{"choice": "allow"}); err != nil || !formReplied {
		t.Fatalf("reply form: %v replied=%v", err, formReplied)
	}
	forms, err := c.PendingForms(ctx, "ses_1")
	if err != nil || len(forms) != 1 || forms[0].ID != "form_1" || len(forms[0].Fields) != 1 {
		t.Fatalf("pending forms: %+v err=%v", forms, err)
	}
	if forms[0].Fields[0].Key != "q0" || !forms[0].Fields[0].Required || len(forms[0].Fields[0].Options) != 1 {
		t.Fatalf("pending form field = %+v", forms[0].Fields[0])
	}
	if err := c.CancelForm(ctx, "ses_1", "form_1"); err != nil {
		t.Fatalf("cancel form: %v", err)
	}
	msgs, err := c.Messages(ctx, "ses_1")
	if err != nil || len(msgs) != 2 || msgs[1].Text != "hello" {
		t.Fatalf("messages: %+v err=%v", msgs, err)
	}
	if err := c.ResolvePermission(ctx, agent.Permission{ID: "per_1", SessionID: "ses_1", V2: true}, "once"); err != nil || !replied {
		t.Fatalf("resolve: %v replied=%v", err, replied)
	}
	providers, err := c.ListProviders(ctx)
	if err != nil || len(providers) != 1 || len(providers[0].Models) != 1 {
		t.Fatalf("providers: %+v err=%v", providers, err)
	}
}

func TestV2StreamOnce(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/global/health":
			http.NotFound(w, r)
		case "/api/info":
			writeTestJSON(w, map[string]any{"version": "2.4.4"})
		case "/api/event":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"id\":\"evt_1\",\"type\":\"server.connected\",\"data\":{}}\n\n"))
			_, _ = w.Write([]byte("data: {\"id\":\"evt_2\",\"type\":\"session.text.delta\",\"data\":{\"sessionID\":\"ses_1\",\"delta\":\"hi\"}}\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := New(Config{BaseURL: srv.URL, RequestTimeout: 5 * time.Second})
	if _, err := c.Health(context.Background()); err != nil {
		t.Fatal(err)
	}
	ch := make(chan agent.Event, 4)
	_ = c.streamOnce(context.Background(), ch)
	if first := <-ch; first.Type != agent.EventConnected {
		t.Fatalf("first = %+v", first)
	}
	if second := <-ch; second.Type != EventTextDelta || second.Delta != "hi" {
		t.Fatalf("second = %+v", second)
	}
}
