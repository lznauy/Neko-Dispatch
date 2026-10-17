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
