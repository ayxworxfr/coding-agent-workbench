package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

func newFakeTelegramAPI(t *testing.T, onRequest func(path string, body []byte)) (*tgbotapi.BotAPI, string) {
	t.Helper()
	token := "test-token"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/bot"+token+"/getMe" {
			_, _ = io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"t","username":"bot"}}`)
			return
		}
		if onRequest != nil {
			onRequest(r.URL.Path, body)
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":99,"chat":{"id":123,"type":"private"}}}`)
	}))
	t.Cleanup(server.Close)
	api, err := tgbotapi.NewBotAPIWithClient(token, server.URL+"/bot%s/%s", &http.Client{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("fake api: %v", err)
	}
	return api, token
}

func TestDispatchPreservesMessageThreadID(t *testing.T) {
	bot, err := New("123:abc", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	var got domain.Inbound
	handler := telegramTestHandler(func(_ context.Context, in domain.Inbound) error {
		got = in
		return nil
	})
	raw := rawUpdate{
		UpdateID: 11,
		Message:  json.RawMessage(`{"message_id":5,"message_thread_id":42,"from":{"id":123},"chat":{"id":-1001},"text":"hello topic","date":0}`),
	}
	update, threadID, err := decodeRawUpdate(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := bot.dispatchThread(context.Background(), handler, nil, update, threadID); err != nil {
		t.Fatal(err)
	}
	if got.ThreadID != "42" || got.ChatID != "-1001" {
		t.Fatalf("inbound = %+v", got)
	}

	api, _ := newFakeTelegramAPI(t, nil)
	got = domain.Inbound{}
	raw = rawUpdate{
		UpdateID: 12,
		CallbackQuery: json.RawMessage(`{"id":"cb-1","from":{"id":123},` +
			`"message":{"message_id":5,"message_thread_id":7,"chat":{"id":-1001},"date":0},"data":"ap:abc:once"}`),
	}
	update, threadID, err = decodeRawUpdate(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := bot.dispatchThread(context.Background(), handler, api, update, threadID); err != nil {
		t.Fatal(err)
	}
	if got.ThreadID != "7" {
		t.Fatalf("callback inbound = %+v", got)
	}
}

func TestSendUsesMessageThreadID(t *testing.T) {
	gotThread := ""
	api, token := newFakeTelegramAPI(t, func(path string, body []byte) {
		if strings.HasSuffix(path, "/sendMessage") {
			values, _ := url.ParseQuery(string(body))
			gotThread = values.Get("message_thread_id")
		}
	})
	bot, err := New(token, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	bot.setAPI(api)
	if _, err := bot.Send(context.Background(), domain.ChatRef{
		Platform: domain.PlatformTelegram,
		ChatID:   "123",
		ThreadID: "42",
	}, domain.Outbound{Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	if gotThread != "42" {
		t.Fatalf("message_thread_id = %q", gotThread)
	}
}

func TestPollRetriesTransientErrorAndRedactsToken(t *testing.T) {
	token := "123:secret-token"
	var (
		mu          sync.Mutex
		updatesDone int
		got         domain.Inbound
		logBuf      strings.Builder
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			_, _ = io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"t","username":"bot"}}`)
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			mu.Lock()
			updatesDone++
			call := updatesDone
			mu.Unlock()
			if call == 1 {
				hj, ok := w.(http.Hijacker)
				if !ok {
					t.Error("server does not support hijacking")
					return
				}
				conn, _, err := hj.Hijack()
				if err == nil {
					_ = conn.Close()
				}
				return
			}
			_, _ = io.WriteString(w, `{"ok":true,"result":[{"update_id":5,"message":{"message_id":1,"message_thread_id":42,"from":{"id":123},"chat":{"id":-1001},"text":"hi","date":0}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	api, err := tgbotapi.NewBotAPIWithClient(token, server.URL+"/bot%s/%s", &http.Client{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	bot, err := New(token, slog.New(slog.NewTextHandler(&logBuf, nil)))
	if err != nil {
		t.Fatal(err)
	}
	bot.pollRetryDelay = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handler := telegramTestHandler(func(_ context.Context, in domain.Inbound) error {
		mu.Lock()
		got = in
		mu.Unlock()
		cancel()
		return nil
	})
	err = bot.poll(ctx, handler, api)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("poll err = %v, want context.Canceled", err)
	}
	if strings.Contains(logBuf.String(), token) {
		t.Fatalf("poll log leaked token: %s", logBuf.String())
	}
	if !strings.Contains(logBuf.String(), "telegram poll failed") {
		t.Fatalf("poll did not log retry: %s", logBuf.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if got.ThreadID != "42" || got.ChatID != "-1001" {
		t.Fatalf("inbound after retry = %+v", got)
	}
}
