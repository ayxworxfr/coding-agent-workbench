package feishu

import (
	"context"
	"log/slog"
	"testing"

	larkevent "github.com/larksuite/oapi-sdk-go/v3/event"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

func strPtr(s string) *string { return &s }

func TestExtractMessageFileAndImage(t *testing.T) {
	bot, err := New("app", "secret", false, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	fileType := larkim.MsgTypeFile
	fileContent := `{"file_key":"file_v3_1","file_name":"报告.pdf"}`
	text, files, ok := bot.extractMessage(&larkim.EventMessage{
		MessageId:   strPtr("om_1"),
		MessageType: &fileType,
		Content:     &fileContent,
	})
	if !ok || text != "" || len(files) != 1 || files[0].Name != "报告.pdf" || files[0].Open == nil {
		t.Fatalf("file extract = text=%q files=%+v ok=%v", text, files, ok)
	}

	imageType := larkim.MsgTypeImage
	imageContent := `{"image_key":"img_v3_1"}`
	_, files, ok = bot.extractMessage(&larkim.EventMessage{
		MessageId:   strPtr("om_2"),
		MessageType: &imageType,
		Content:     &imageContent,
	})
	if !ok || len(files) != 1 || files[0].Name != "image" || files[0].Open == nil {
		t.Fatalf("image extract = files=%+v ok=%v", files, ok)
	}

	textType := larkim.MsgTypeText
	textContent := `{"text":"@_user_1 你好"}`
	gotText, files, ok := bot.extractMessage(&larkim.EventMessage{
		MessageType: &textType,
		Content:     &textContent,
	})
	if !ok || gotText != "@_user_1 你好" || len(files) != 0 {
		t.Fatalf("text extract = text=%q files=%+v ok=%v", gotText, files, ok)
	}

	postType := "post"
	if _, _, ok := bot.extractMessage(&larkim.EventMessage{
		MessageType: &postType,
		Content:     &textContent,
	}); ok {
		t.Fatal("unsupported message type was accepted")
	}
}

func TestExtractPostWithTextAndFiles(t *testing.T) {
	bot, err := New("app", "secret", false, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	postType := larkim.MsgTypePost
	content := `{"title":"","content":[[{"tag":"text","text":"这是账本"}]],"content_v2":[[{"tag":"text","text":"这是账本"}]],"files":[{"file_key":"file_v3_1","file_name":"amount.csv","is_folder":false},{"file_key":"file_v3_folder","file_name":"dir","is_folder":true}]}`
	text, files, ok := bot.extractMessage(&larkim.EventMessage{
		MessageId:   strPtr("om_post"),
		MessageType: &postType,
		Content:     &content,
	})
	if !ok || text != "这是账本" || len(files) != 1 || files[0].Name != "amount.csv" || files[0].Open == nil {
		t.Fatalf("post extract = text=%q files=%+v ok=%v", text, files, ok)
	}

	imagePost := `{"content":[[{"tag":"text","text":"看这张图"},{"tag":"img","image_key":"img_v3_1"}]]}`
	text, files, ok = bot.extractMessage(&larkim.EventMessage{
		MessageId:   strPtr("om_post_img"),
		MessageType: &postType,
		Content:     &imagePost,
	})
	if !ok || text != "看这张图" || len(files) != 1 || files[0].Name != "image" || files[0].Open == nil {
		t.Fatalf("post image extract = text=%q files=%+v ok=%v", text, files, ok)
	}
}

func TestPostMessageReachesHandler(t *testing.T) {
	bot, err := New("app", "secret", false, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	openID, chatID, msgID := "ou_1", "oc_1", "om_post"
	chatType := "p2p"
	msgType := larkim.MsgTypePost
	content := `{"content":[[{"tag":"text","text":"总结一下"}]],"files":[{"file_key":"file_v3_1","file_name":"notes.txt","is_folder":false}]}`
	event := &larkim.P2MessageReceiveV1{
		EventV2Base: &larkevent.EventV2Base{
			Header: &larkevent.EventHeader{EventID: "evt-post"},
		},
		Event: &larkim.P2MessageReceiveV1Data{
			Sender: &larkim.EventSender{
				SenderId: &larkim.UserId{OpenId: &openID},
			},
			Message: &larkim.EventMessage{
				MessageId:   &msgID,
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
	if got.Text != "总结一下" || len(got.Files) != 1 || got.Files[0].Name != "notes.txt" {
		t.Fatalf("inbound = text=%q files=%+v", got.Text, got.Files)
	}
}

func TestFileMessageReachesHandler(t *testing.T) {
	bot, err := New("app", "secret", false, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	openID, chatID, msgID := "ou_1", "oc_1", "om_1"
	msgType := larkim.MsgTypeFile
	content := `{"file_key":"file_v3_1","file_name":"notes.txt"}`
	event := &larkim.P2MessageReceiveV1{
		EventV2Base: &larkevent.EventV2Base{
			Header: &larkevent.EventHeader{EventID: "evt-file"},
		},
		Event: &larkim.P2MessageReceiveV1Data{
			Sender: &larkim.EventSender{
				SenderId: &larkim.UserId{OpenId: &openID},
			},
			Message: &larkim.EventMessage{
				MessageId:   &msgID,
				ChatId:      &chatID,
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
	if got.Kind != domain.InboundMessage || got.EventID != "msg:evt-file" || got.UserID != openID || got.ChatID != chatID {
		t.Fatalf("inbound = %+v", got)
	}
	if len(got.Files) != 1 || got.Files[0].Name != "notes.txt" {
		t.Fatalf("files = %+v", got.Files)
	}
}

func TestFeishuFileTypeAndImageDetection(t *testing.T) {
	cases := map[string]string{
		"a.pdf": "pdf", "b.docx": "doc", "c.xlsx": "xls", "d.pptx": "ppt",
		"e.mp4": "mp4", "f.opus": "opus", "g.zip": "stream", "h": "stream",
	}
	for name, want := range cases {
		if got := feishuFileType(name); got != want {
			t.Fatalf("feishuFileType(%q) = %q, want %q", name, got, want)
		}
	}
	if !isFeishuImage("shot.png", "", 100) {
		t.Fatal("png should be sent as an image")
	}
	if isFeishuImage("shot.svg", "image/svg+xml", 100) {
		t.Fatal("svg must be sent as a file")
	}
	if isFeishuImage("big.png", "", 11<<20) {
		t.Fatal("oversized png must be sent as a file")
	}
}
