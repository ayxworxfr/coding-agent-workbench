package telegram

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

func TestTelegramMessageFiles(t *testing.T) {
	msg := &tgbotapi.Message{
		Document: &tgbotapi.Document{
			FileID: "doc-1", FileName: "报告.pdf", MimeType: "application/pdf", FileSize: 123,
		},
	}
	files := telegramMessageFiles(nil, "token", msg)
	if len(files) != 1 || files[0].Name != "报告.pdf" || files[0].MIME != "application/pdf" || files[0].Size != 123 || files[0].Open == nil {
		t.Fatalf("document files = %+v", files)
	}

	msg = &tgbotapi.Message{
		Photo: []tgbotapi.PhotoSize{
			{FileID: "small", Width: 100, Height: 100, FileSize: 10},
			{FileID: "big", Width: 800, Height: 600, FileSize: 100},
		},
	}
	files = telegramMessageFiles(nil, "token", msg)
	if len(files) != 1 || files[0].Name != "photo.jpg" || files[0].Size != 100 {
		t.Fatalf("photo files = %+v", files)
	}

	// Telegram also populates Document for animations; keep it to one file.
	msg = &tgbotapi.Message{
		Animation: &tgbotapi.Animation{FileID: "anim", FileName: "fun.gif", MimeType: "image/gif", FileSize: 20},
		Document:  &tgbotapi.Document{FileID: "doc", FileName: "fun.gif", FileSize: 20},
	}
	files = telegramMessageFiles(nil, "token", msg)
	if len(files) != 1 || files[0].Name != "fun.gif" {
		t.Fatalf("animation files = %+v", files)
	}

	if files := telegramMessageFiles(nil, "token", &tgbotapi.Message{}); files != nil {
		t.Fatalf("plain message files = %+v", files)
	}
}

func TestIsTelegramPhoto(t *testing.T) {
	if !isTelegramPhoto(domain.FileAttachment{Name: "a.png", Data: []byte("x")}) {
		t.Fatal("small png should use sendPhoto")
	}
	if isTelegramPhoto(domain.FileAttachment{Name: "a.gif", Data: []byte("x")}) {
		t.Fatal("gif should be a document")
	}
	if isTelegramPhoto(domain.FileAttachment{Name: "a.pdf", Data: []byte("x")}) {
		t.Fatal("pdf should be a document")
	}
}

type telegramTestHandler func(context.Context, domain.Inbound) error

func (f telegramTestHandler) Handle(ctx context.Context, in domain.Inbound) error {
	return f(ctx, in)
}

func TestDispatchDocumentWithCaption(t *testing.T) {
	bot, err := New("123:abc", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	var got domain.Inbound
	handler := telegramTestHandler(func(_ context.Context, in domain.Inbound) error {
		got = in
		return nil
	})
	update := tgbotapi.Update{
		UpdateID: 7,
		Message: &tgbotapi.Message{
			MessageID: 5,
			From:      &tgbotapi.User{ID: 123},
			Chat:      &tgbotapi.Chat{ID: 456},
			Caption:   "总结附件",
			Document: &tgbotapi.Document{
				FileID: "file-1", FileName: "report.pdf", MimeType: "application/pdf", FileSize: 42,
			},
		},
	}
	if err := bot.dispatch(context.Background(), handler, nil, update); err != nil {
		t.Fatal(err)
	}
	if got.Text != "总结附件" || got.EventID != "msg:7" || got.UserID != "123" || got.ChatID != "456" {
		t.Fatalf("inbound = %+v", got)
	}
	if len(got.Files) != 1 || got.Files[0].Name != "report.pdf" || got.Files[0].Size != 42 {
		t.Fatalf("files = %+v", got.Files)
	}
}

func TestDispatchQuotedDocument(t *testing.T) {
	bot, err := New("123:abc", slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	var got domain.Inbound
	handler := telegramTestHandler(func(_ context.Context, in domain.Inbound) error {
		got = in
		return nil
	})
	update := tgbotapi.Update{
		UpdateID: 8,
		Message: &tgbotapi.Message{
			MessageID: 6,
			From:      &tgbotapi.User{ID: 123},
			Chat:      &tgbotapi.Chat{ID: 456},
			Caption:   "总结附件",
			ReplyToMessage: &tgbotapi.Message{
				MessageID: 3,
				Document: &tgbotapi.Document{
					FileID: "file-2", FileName: "report.pdf", MimeType: "application/pdf", FileSize: 42,
				},
			},
		},
	}
	if err := bot.dispatch(context.Background(), handler, nil, update); err != nil {
		t.Fatal(err)
	}
	if got.Text != "总结附件" || got.EventID != "msg:8" {
		t.Fatalf("inbound = %+v", got)
	}
	if len(got.Files) != 1 || got.Files[0].Name != "report.pdf" || got.Files[0].Size != 42 {
		t.Fatalf("files = %+v", got.Files)
	}
}

func TestSendFileUploadsDocument(t *testing.T) {
	token := "test-token"
	var (
		mu       sync.Mutex
		requests []string
		fileName string
		fileBody string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/bot" + token + "/getMe":
			_, _ = io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"t","username":"bot"}}`)
		case "/bot" + token + "/sendDocument":
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("parse multipart: %v", err)
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			file, header, err := r.FormFile("document")
			if err != nil {
				t.Errorf("form file: %v", err)
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			data, _ := io.ReadAll(file)
			_ = file.Close()
			mu.Lock()
			fileName = header.Filename
			fileBody = string(data)
			mu.Unlock()
			_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":99,"chat":{"id":123,"type":"private"}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	api, err := tgbotapi.NewBotAPIWithClient(token, server.URL+"/bot%s/%s", &http.Client{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	bot, err := New(token, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	bot.setAPI(api)
	ref, err := bot.Send(context.Background(), domain.ChatRef{
		Platform: domain.PlatformTelegram,
		ChatID:   "123",
	}, domain.Outbound{
		Files: []domain.FileAttachment{{
			Name: "report.txt", MIME: "text/plain", Data: []byte("hello"),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ref.MessageID != "99" {
		t.Fatalf("ref = %+v", ref)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 2 || !strings.HasSuffix(requests[1], "/sendDocument") {
		t.Fatalf("requests = %v", requests)
	}
	if fileName != "report.txt" || fileBody != "hello" {
		t.Fatalf("uploaded file = %q %q", fileName, fileBody)
	}
	payload, _ := json.Marshal(ref)
	if !strings.Contains(string(payload), "99") {
		t.Fatalf("ref payload = %s", payload)
	}
}
