package wecom

import (
	"encoding/json"
	"testing"
)

func TestParseCallbackImage(t *testing.T) {
	body := []byte(`{
		"msgid": "m-1",
		"aibotid": "bot-1",
		"chatid": "chat-1",
		"chattype": "group",
		"from": {"userid": "user-1"},
		"msgtype": "image",
		"image": {"url": "https://cdn.example.com/img.jpg", "aeskey": "dGhpcy1pcy1hLTMyLWJ5dGUta2V5LWFhYWFhYWFhYWFhYQ=="}
	}`)
	msg, ok := parseCallback(body)
	if !ok {
		t.Fatal("parseCallback ok = false")
	}
	if msg.MsgType != "image" || msg.ImageURL != "https://cdn.example.com/img.jpg" {
		t.Fatalf("msg = %#v", msg)
	}
	if msg.ImageAESKey != "dGhpcy1pcy1hLTMyLWJ5dGUta2V5LWFhYWFhYWFhYWFhYQ==" {
		t.Fatalf("ImageAESKey = %q", msg.ImageAESKey)
	}
	if msg.Text != "" {
		t.Fatalf("image message should carry no text, got %q", msg.Text)
	}
}

func TestParseCallbackImageMissingURL(t *testing.T) {
	// Missing url decodes to an empty ImageURL; the router rejects that.
	body := []byte(`{"msgid":"m-2","chatid":"c","chattype":"group","from":{"userid":"u"},"msgtype":"image","image":{}}`)
	msg, ok := parseCallback(body)
	if !ok || msg.ImageURL != "" {
		t.Fatalf("msg = %#v ok=%v, want empty ImageURL", msg, ok)
	}
}

var _ = json.Marshal // keep the json import stable for future fixtures

func TestParseCallbackMixedAndQuotedImages(t *testing.T) {
	for _, tc := range []struct {
		name, content, wantText string
		urls, keys              []string
	}{
		{"mixed", `"msgtype":"mixed","mixed":{"msg_item":[{"msgtype":"text","text":{"content":"@Bot"}},{"msgtype":"text","text":{"content":"比较这两张图"}},{"msgtype":"image","image":{"url":"https://cdn/first","aeskey":"key-one"}},{"msgtype":"image","image":{"url":"https://cdn/second","aeskey":"key-two"}}]}`, "@Bot\n比较这两张图", []string{"https://cdn/first", "https://cdn/second"}, []string{"key-one", "key-two"}},
		{"quoted image", `"msgtype":"text","text":{"content":"@Bot 分析引用图片"},"quote":{"msgtype":"image","image":{"url":"https://cdn/quote","aeskey":"quote-key"}}`, "@Bot 分析引用图片", []string{"https://cdn/quote"}, []string{"quote-key"}},
		{"quoted mixed", `"msgtype":"image","image":{"url":"https://cdn/current","aeskey":"current-key"},"quote":{"msgtype":"mixed","mixed":{"msg_item":[{"msgtype":"text","text":{"content":"原图说明"}},{"msgtype":"image","image":{"url":"https://cdn/quote","aeskey":"quote-key"}}]}}`, "", []string{"https://cdn/current", "https://cdn/quote"}, []string{"current-key", "quote-key"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"msgid":"mixed-1","chattype":"group","chatid":"chat","from":{"userid":"u"},` + tc.content + `}`)
			msg, ok := parseCallback(body)
			if !ok || msg.Text != tc.wantText {
				t.Fatalf("text=%q ok=%v, want %q", msg.Text, ok, tc.wantText)
			}
			if tc.name == "quoted mixed" && msg.QuotedText != "原图说明" {
				t.Fatalf("quoted caption lost: %q", msg.QuotedText)
			}
			images := msg.ImageAttachments()
			if len(images) != len(tc.urls) {
				t.Fatalf("images=%+v", images)
			}
			for i, image := range images {
				if image.URL != tc.urls[i] || image.AESKey != tc.keys[i] {
					t.Fatalf("image %d lost URL/key pairing: %+v", i, image)
				}
			}
		})
	}
}

func TestParseCallbackQuotedTextKeepsCurrentInstructionSeparate(t *testing.T) {
	msg, ok := parseCallback([]byte(`{"msgtype":"text","text":{"content":"@Bot /file report.pdf"},"quote":{"msgtype":"text","text":{"content":"旧消息"}}}`))
	if !ok || msg.Text != "@Bot /file report.pdf" || msg.QuotedText != "旧消息" {
		t.Fatalf("quoted background polluted current instruction: %+v", msg)
	}
}
