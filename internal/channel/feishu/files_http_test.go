package feishu

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	lark "github.com/larksuite/oapi-sdk-go/v3"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	larkevent "github.com/larksuite/oapi-sdk-go/v3/event"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

func TestMessageResourceOpensLazily(t *testing.T) {
	var resourceCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"code":0,"msg":"ok","expire":7200,"tenant_access_token":"tok"}`)
		case "/open-apis/im/v1/messages/om_1/resources/file_v3_1":
			resourceCalls.Add(1)
			if got := r.URL.Query().Get("type"); got != "file" {
				t.Errorf("resource type = %q", got)
			}
			_, _ = io.WriteString(w, "file body")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	api := lark.NewClient("app", "secret",
		lark.WithOpenBaseUrl(server.URL),
		lark.WithLogLevel(larkcore.LogLevelError),
	)
	bot := &Bot{api: api, log: slog.Default()}
	msgID := "om_1"
	msgType := larkim.MsgTypeFile
	content := `{"file_key":"file_v3_1","file_name":"notes.txt"}`
	_, files, ok := bot.extractMessage(&larkim.EventMessage{
		MessageId:   &msgID,
		MessageType: &msgType,
		Content:     &content,
	})
	if !ok || len(files) != 1 {
		t.Fatalf("extract = ok=%v files=%+v", ok, files)
	}
	if resourceCalls.Load() != 0 {
		t.Fatal("resource was downloaded before Open was called")
	}
	rc, err := files[0].Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "file body" || resourceCalls.Load() != 1 {
		t.Fatalf("resource body = %q calls=%d", data, resourceCalls.Load())
	}
}

func TestQuotedFileInReplyIsAttached(t *testing.T) {
	var resourceCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"code":0,"msg":"ok","expire":7200,"tenant_access_token":"tok"}`)
		case "/open-apis/im/v1/messages/om_parent":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"code":0,"msg":"ok","data":{"items":[{"message_id":"om_parent","msg_type":"file","body":{"content":"{\"file_key\":\"file_v3_1\",\"file_name\":\"notes.txt\"}"}}]}}`)
		case "/open-apis/im/v1/messages/om_parent/resources/file_v3_1":
			resourceCalls.Add(1)
			if got := r.URL.Query().Get("type"); got != "file" {
				t.Errorf("resource type = %q", got)
			}
			_, _ = io.WriteString(w, "quoted file body")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	api := lark.NewClient("app", "secret",
		lark.WithOpenBaseUrl(server.URL),
		lark.WithLogLevel(larkcore.LogLevelError),
	)
	bot := &Bot{api: api, log: slog.Default()}
	openID, chatID, msgID, parentID := "ou_1", "oc_1", "om_child", "om_parent"
	chatType := "p2p"
	msgType := larkim.MsgTypeText
	content := `{"text":"看看这个文件"}`
	event := &larkim.P2MessageReceiveV1{
		EventV2Base: &larkevent.EventV2Base{
			Header: &larkevent.EventHeader{EventID: "evt-quote"},
		},
		Event: &larkim.P2MessageReceiveV1Data{
			Sender: &larkim.EventSender{SenderId: &larkim.UserId{OpenId: &openID}},
			Message: &larkim.EventMessage{
				MessageId:   &msgID,
				ParentId:    &parentID,
				ChatId:      &chatID,
				ChatType:    &chatType,
				MessageType: &msgType,
				Content:     &content,
			},
		},
	}
	var got domain.Inbound
	handler := handlerFunc(func(_ context.Context, in domain.Inbound) error {
		got = in
		return nil
	})
	if err := bot.onMessage(context.Background(), handler, event); err != nil {
		t.Fatal(err)
	}
	if got.Text != "看看这个文件" || len(got.Files) != 1 || got.Files[0].Name != "notes.txt" {
		t.Fatalf("inbound = text=%q files=%+v", got.Text, got.Files)
	}
	if resourceCalls.Load() != 0 {
		t.Fatal("resource was downloaded before Open was called")
	}
	rc, err := got.Files[0].Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "quoted file body" || resourceCalls.Load() != 1 {
		t.Fatalf("resource body = %q calls=%d", data, resourceCalls.Load())
	}
}

func TestSendFileUploadsAndSendsMessage(t *testing.T) {
	var (
		mu       sync.Mutex
		uploaded bool
		sentBody map[string]string
		paths    []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_, _ = io.WriteString(w, `{"code":0,"msg":"ok","expire":7200,"tenant_access_token":"tok"}`)
		case "/open-apis/im/v1/files":
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("parse upload: %v", err)
				return
			}
			if got := r.FormValue("file_type"); got != "pdf" {
				t.Errorf("file_type = %q", got)
			}
			if got := r.FormValue("file_name"); got != "报告.pdf" {
				t.Errorf("file_name = %q", got)
			}
			file, _, err := r.FormFile("file")
			if err != nil {
				t.Errorf("upload file: %v", err)
				return
			}
			data, _ := io.ReadAll(file)
			_ = file.Close()
			if string(data) != "%PDF-data" {
				t.Errorf("uploaded data = %q", data)
			}
			mu.Lock()
			uploaded = true
			mu.Unlock()
			_, _ = io.WriteString(w, `{"code":0,"msg":"ok","data":{"file_key":"file_key_1"}}`)
		case "/open-apis/im/v1/messages":
			if got := r.URL.Query().Get("receive_id_type"); got != "chat_id" {
				t.Errorf("receive_id_type = %q", got)
			}
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode message: %v", err)
				return
			}
			mu.Lock()
			sentBody = body
			mu.Unlock()
			_, _ = io.WriteString(w, `{"code":0,"msg":"ok","data":{"message_id":"om_1"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	api := lark.NewClient("app", "secret",
		lark.WithOpenBaseUrl(server.URL),
		lark.WithLogLevel(larkcore.LogLevelError),
	)
	bot := &Bot{api: api, log: slog.Default()}
	ref, err := bot.Send(context.Background(), domain.ChatRef{
		Platform: domain.PlatformFeishu,
		ChatID:   "oc_1",
	}, domain.Outbound{
		Files: []domain.FileAttachment{{
			Name: "报告.pdf", MIME: "application/pdf", Data: []byte("%PDF-data"),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ref.MessageID != "om_1" {
		t.Fatalf("ref = %+v", ref)
	}
	mu.Lock()
	defer mu.Unlock()
	if !uploaded {
		t.Fatal("file was not uploaded")
	}
	if sentBody["receive_id"] != "oc_1" || sentBody["msg_type"] != "file" {
		t.Fatalf("message body = %+v", sentBody)
	}
	var content map[string]string
	if err := json.Unmarshal([]byte(sentBody["content"]), &content); err != nil {
		t.Fatalf("content = %q: %v", sentBody["content"], err)
	}
	if content["file_key"] != "file_key_1" {
		t.Fatalf("content = %+v", content)
	}
	if strings.Count(strings.Join(paths, ","), "/open-apis/im/v1/messages") != 1 {
		t.Fatalf("message calls = %v", paths)
	}
}
