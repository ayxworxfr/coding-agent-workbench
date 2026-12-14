package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
)

func TestV1ReplyFormUnsupported(t *testing.T) {
	c := New(Config{BaseURL: "http://127.0.0.1:1"})
	if err := c.ReplyForm(context.Background(), "ses_1", "form_1", map[string]any{"choice": "allow"}); !errors.Is(err, agent.ErrFormUnsupported) {
		t.Fatalf("err = %v", err)
	}
}

func TestHealthCreateAndPrompt(t *testing.T) {
	var created bool
	var prompted bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/global/health":
			writeTestJSON(w, map[string]any{"healthy": true, "version": "2.0.0"})
		case r.URL.Path == "/session" && r.Method == http.MethodPost:
			if got := r.URL.Query().Get("directory"); got != "/work" {
				t.Errorf("directory = %q", got)
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["title"] != "test" {
				t.Errorf("title = %v", body["title"])
			}
			created = true
			writeTestJSON(w, map[string]any{"id": "ses_1", "title": "test", "directory": "/work"})
		case r.URL.Path == "/session/ses_1/prompt_async" && r.Method == http.MethodPost:
			var body promptRequest
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.Parts) != 1 || body.Parts[0].Text != "hi" {
				t.Errorf("prompt body = %+v", body)
			}
			if body.Model == nil || body.Model.ProviderID != "deepseek" || body.Model.ModelID != "deepseek-flash" {
				t.Errorf("model = %+v", body.Model)
			}
			prompted = true
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := New(Config{BaseURL: srv.URL, Provider: "deepseek", Model: "deepseek-flash", RequestTimeout: 5 * time.Second})
	ctx := context.Background()
	version, err := c.Health(ctx)
	if err != nil || version != "2.0.0" {
		t.Fatalf("health: version=%q err=%v", version, err)
	}
	session, err := c.CreateSession(ctx, "test", "/work")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if session.ID != "ses_1" || !created {
		t.Fatalf("unexpected session: %+v", session)
	}
	if err := c.Prompt(ctx, session, "hi"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	if !prompted {
		t.Fatal("prompt endpoint was not called")
	}
}

func TestResolvePermissionFallback(t *testing.T) {
	var legacy bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/permission/per_1/reply":
			http.NotFound(w, r)
		case r.URL.Path == "/session/ses_1/permissions/per_1":
			legacy = true
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["response"] != "once" {
				t.Errorf("response = %q", body["response"])
			}
			writeTestJSON(w, true)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := New(Config{BaseURL: srv.URL, RequestTimeout: 5 * time.Second})
	err := c.ResolvePermission(context.Background(), agent.Permission{
		ID: "per_1", SessionID: "ses_1", V2: true,
	}, "once")
	if err != nil {
		t.Fatalf("resolve permission: %v", err)
	}
	if !legacy {
		t.Fatal("legacy fallback was not called")
	}
}

func TestMessages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/session/ses_1/message" {
			http.NotFound(w, r)
			return
		}
		writeTestJSON(w, []map[string]any{
			{"info": map[string]any{"role": "user"}, "parts": []map[string]any{{"type": "text", "text": "hi"}}},
			{"info": map[string]any{"role": "assistant"}, "parts": []map[string]any{{"type": "text", "text": "hello"}}},
		})
	}))
	defer srv.Close()

	c := New(Config{BaseURL: srv.URL, RequestTimeout: 5 * time.Second})
	msgs, err := c.Messages(context.Background(), "ses_1")
	if err != nil {
		t.Fatalf("messages: %v", err)
	}
	if len(msgs) != 2 || msgs[1].Role != "assistant" || msgs[1].Text != "hello" {
		t.Fatalf("unexpected messages: %+v", msgs)
	}
}

func TestStreamOnce(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/global/event" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"payload\":{\"id\":\"evt_1\",\"type\":\"session.next.text.delta\",\"properties\":{\"sessionID\":\"ses_1\",\"delta\":\"hi\"}}}\n\n"))
	}))
	defer srv.Close()

	c := New(Config{BaseURL: srv.URL, RequestTimeout: 5 * time.Second})
	ch := make(chan agent.Event, 4)
	err := c.streamOnce(context.Background(), ch)
	if err == nil || !strings.Contains(err.Error(), "EOF") {
		t.Fatalf("streamOnce error = %v", err)
	}
	first := <-ch
	if first.Type != agent.EventConnected {
		t.Fatalf("first event = %+v", first)
	}
	second := <-ch
	if second.Type != agent.EventTextDelta || second.Delta != "hi" {
		t.Fatalf("second event = %+v", second)
	}
}

func TestBootstrapInstallsV2Credential(t *testing.T) {
	var posted map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/info":
			writeTestJSON(w, map[string]any{"version": "2.4.4"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/credential":
			writeTestJSON(w, map[string]any{"data": []any{}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/credential":
			_ = json.NewDecoder(r.Body).Decode(&posted)
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := New(Config{BaseURL: srv.URL, AuthProvider: "deepseek", APIKey: "sk-test"})
	if _, err := c.Health(context.Background()); err != nil {
		t.Fatalf("health: %v", err)
	}
	if err := c.Bootstrap(context.Background()); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if posted["integrationID"] != "deepseek" || posted["activate"] != true {
		t.Fatalf("posted = %+v", posted)
	}
	value, _ := posted["value"].(map[string]any)
	if value["type"] != "key" || value["key"] != "sk-test" {
		t.Fatalf("posted value = %+v", posted["value"])
	}
}

func writeTestJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
