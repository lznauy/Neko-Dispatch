package router

import (
	"bytes"
	"context"
	"encoding/json"
	"nekodispatch/session"
	"os"
	"path/filepath"
	"testing"
	"time"

	"nekodispatch/wecom"
)

var testMentionNames = []string{"Bot", "机器人", "同事", "Neko.Bot", "🤖机器人", "Neko（测试）", "Neko Bot"}

func TestConfiguredMentionNames(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
		names             []string
	}{
		{"current bot", "@皮卡丘\u2005分析 @同事", "分析 @同事", []string{"皮卡丘"}},
		{"different bot", "@伊布 分析 @皮卡丘", "分析 @皮卡丘", []string{"伊布"}},
		{"unconfigured", "@皮卡丘 分析", "@皮卡丘 分析", nil},
		{"lowercase spaced alias", "@pikachu bot\u2005分析", "分析", []string{"pikachu bot"}},
		{"case sensitive", "@Pikachu 分析", "@Pikachu 分析", []string{"pikachu"}},
		{"longest alias", "@Pikachu Bot\u2005分析", "分析", []string{"Pikachu", "Pikachu Bot"}},
		{"English prose", "@Bot Explain This\u2005please", "Explain This\u2005please", []string{"Bot"}},
		{"uppercase email", "@Bot 联系 用户@EXAMPLE.COM\u2005谢谢", "联系 用户@EXAMPLE.COM\u2005谢谢", []string{"Bot"}},
		{"domain starts with alias", "用户@Bot.com\u2005", "用户@Bot.com\u2005", []string{"Bot"}},
		{"unknown decorator", "示例 @decorator @Bot", "示例 @decorator", []string{"Bot"}},
		{"name prefix", "@皮卡丘二号 分析", "@皮卡丘二号 分析", []string{"皮卡丘"}},
		{"dotted trailing alias", "/file report @draft.pdf @Neko.Bot", "/file report @draft.pdf", []string{"Neko.Bot"}},
		{"spaced trailing alias", "/file report @draft @pikachu bot\u2005", "/file report @draft", []string{"pikachu bot"}},
		{"unknown bare filename", "/file report @draft", "/file report @draft", []string{"Bot"}},
		{"configured name in code", "保留 `@Bot` @Bot", "保留 `@Bot`", []string{"Bot"}},
		{"configured name in fence", "```\n@Bot\n```\n@Bot", "```\n@Bot\n```", []string{"Bot"}},
		{"configured name in URL", "https://example.com/(@Bot) @Bot", "https://example.com/(@Bot)", []string{"Bot"}},
		{"email domain equals alias", "联系 用户@Neko.Bot 获取资料", "联系 用户@Neko.Bot 获取资料", []string{"Neko.Bot"}},
		{"quoted email domain equals alias", "联系 \"dev team\"@Neko.Bot 获取资料", "联系 \"dev team\"@Neko.Bot 获取资料", []string{"Neko.Bot"}},
		{"email domain native separator", "用户@Neko.Bot\u2005谢谢 @Neko.Bot", "用户@Neko.Bot\u2005谢谢", []string{"Neko.Bot"}},
		{"attached alias in filename", "/file 文档@皮卡丘", "/file 文档@皮卡丘", []string{"皮卡丘"}},
		{"filename and trailing mention", "/file 文档@皮卡丘 @皮卡丘", "/file 文档@皮卡丘", []string{"皮卡丘"}},
		{"filename Unicode separator", "/file 文档@皮卡丘\u2005@皮卡丘\u2005", "/file 文档@皮卡丘", []string{"皮卡丘"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := wecom.Message{ChatType: "group", ChatID: "chat", Text: tc.input}
			if got := normalizeMessage(msg, tc.names...).Text; got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestGroupMentionRemovalAtEveryPosition(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"prefix", "@Bot 看看图片", "看看图片"},
		{"suffix", "看看图片 @Bot", "看看图片"},
		{"dotted display name", "看看图片 @Neko.Bot", "看看图片"},
		{"emoji display name", "看看图片 @🤖机器人", "看看图片"},
		{"native punctuated display name", "@Neko（测试）\u2005看看图片", "看看图片"},
		{"native punctuated suffix", "看看图片 @Neko（测试）\u2005", "看看图片"},
		{"suffix Unicode spacing", "看看图片\u2005@机器人\u2005", "看看图片"},
		{"middle", "请 @Bot 看看图片", "请 看看图片"},
		{"body Unicode spacing", "@Bot 请保留\u2005这段正文", "请保留\u2005这段正文"},
		{"multiple", "@Bot 请 @同事 看看图片 @Bot", "请 看看图片"},
		{"Chinese boundary", "看看图片@机器人", "看看图片"},
		{"punctuation", "看看图片 @Bot。", "看看图片。"},
		{"only mentions", "@Bot @机器人", ""},
		{"email", "联系 dev@example.com @Bot", "联系 dev@example.com"},
		{"package", "使用 @scope/package @Bot", "使用 @scope/package"},
		{"URL", "查看 https://example.com/@user @Bot", "查看 https://example.com/@user"},
		{"inline code", "保留 `@decorator` @Bot", "保留 `@decorator`"},
		{"code block", "```python\n@decorator\ndef f(): pass\n```\n@Bot", "```python\n@decorator\ndef f(): pass\n```"},
		{"inline ticks inside fence", "```text\n包含 ``` 字符 @literal\n```\n@Bot", "```text\n包含 ``` 字符 @literal\n```"},
		{"tilde fence", "~~~text\n包含 ~~~ 字符 @literal\n~~~\n@Bot", "~~~text\n包含 ~~~ 字符 @literal\n~~~"},
		{"escaped tick", "转义\\` 示例 @Bot", "转义\\` 示例"},
		{"unmatched tick", "这个 ` 符号怎么写 @Bot", "这个 ` 符号怎么写"},
		{"unmatched double ticks", "这个 `` 符号怎么写 @Bot", "这个 `` 符号怎么写"},
		{"closing punctuation boundary", "看看（这张图）@Bot", "看看（这张图）"},
		{"body before Unicode separator", "@Bot，请保留正文\u2005", "，请保留正文\u2005"},
		{"spaced native name", "看看图片 @Neko Bot\u2005", "看看图片"},
		{"spaced native prefix", "@Neko Bot\u2005看看图片", "看看图片"},
		{"international email", "联系 用户@example.com @Bot", "联系 用户@example.com"},
		{"quoted dotted mention", "看看 \"@Neko.Bot\"", "看看 \"\""},
		{"quoted email", "联系 \"dev team\"@example.com @Bot", "联系 \"dev team\"@example.com"},
		{"quoted email period", "联系 \"dev team\"@example.com. @Bot", "联系 \"dev team\"@example.com."},
		{"international email period", "联系 用户@example.com. @Bot", "联系 用户@example.com."},
		{"ambiguous dotted Chinese adjacency", "看看@Neko.Bot\u2005", "看看@Neko.Bot\u2005"},
		{"ASCII punctuation boundary", "看看!@Bot", "看看!"},
		{"indented code", "示例：\n\n    @decorator\n    def f(): pass\n\n@Bot", "示例：\n\n    @decorator\n    def f(): pass"},
		{"tab indented code", "示例：\n\n\t@decorator\n\n@Bot", "示例：\n\n\t@decorator"},
		{"paragraph code boundary", "这个 ` 是符号\n\n看看 @Bot\n\n保留 `@literal`", "这个 ` 是符号\n\n看看\n\n保留 `@literal`"},
		{"multiline inline code", "保留 `代码\n@literal` @Bot", "保留 `代码\n@literal`"},
		{"inline opener before fenced block", "这个 ` 是符号\n```text\n@literal `\n```\n@Bot", "这个 ` 是符号\n```text\n@literal `\n```"},
		{"whitespace blank paragraph", "这个 ` 是符号\n \t\n看看 @Bot\n\n保留 `@literal`", "这个 ` 是符号\n \t\n看看\n\n保留 `@literal`"},
		{"indent does not interrupt paragraph", "正文\n    @Bot", "正文"},
		{"quoted tilde fence", "> ~~~text\n> @literal\n> ~~~\n@Bot", "> ~~~text\n> @literal\n> ~~~"},
		{"unclosed quoted fence", "> ~~~text\n> @literal\n@Bot", "> ~~~text\n> @literal"},
		{"quoted backtick fence", "> ```text\n> @literal\n> ```\n@Bot", "> ```text\n> @literal\n> ```"},
		{"URL parentheses", "查看 https://example.com/(@user) @Bot", "查看 https://example.com/(@user)"},
		{"URL query punctuation", "查看 https://example.com/?q=(@user) @Bot", "查看 https://example.com/?q=(@user)"},
		{"at filename", "/file @report.pdf @Bot", "/file @report.pdf"},
		{"at filename with prefix", "@Bot /file @report.pdf @Bot", "/file @report.pdf"},
		{"leading code indentation", "    @decorator\n    def f(): pass\n\n@Bot", "    @decorator\n    def f(): pass"},
		{"mention before indented code", "@Bot\n\n    @decorator", "    @decorator"},
		{"untouched outer whitespace", "\n  正文 @Bot 中间  \n", "\n  正文 中间  \n"},
		{"literal at", "保留 @ 符号 @Bot", "保留 @ 符号"},
		{"decorator call", "@Component() 示例 @Bot", "@Component() 示例"},
		{"English body separator", "@Bot explain this\u2005please", "explain this\u2005please"},
		{"international email separator", "@Bot\u2005联系 用户@example.com\u2005谢谢", "联系 用户@example.com\u2005谢谢"},
		{"spaced at filename", "@Bot\u2005/file quarterly @draft.pdf", "/file quarterly @draft.pdf"},
		{"spaced at filename suffix", "@Bot\u2005/file quarterly @draft.pdf @Bot", "/file quarterly @draft.pdf"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := wecom.Message{ChatType: "group", ChatID: "chat", Text: tc.input}
			if got := normalizeMessage(msg, testMentionNames...).Text; got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestQuotedGroupMentionsAreNotContext(t *testing.T) {
	msg := wecom.Message{ChatType: "group", ChatID: "chat", Text: "分析 @Bot", QuotedText: "@同事 之前的说明 @Bot"}
	if got := messageText(normalizeMessage(msg, testMentionNames...)); got != "分析\n\n[引用消息，仅作背景]\n之前的说明" {
		t.Fatalf("quoted mention leaked: %q", got)
	}
	msg.Text = "@Bot"
	msg.QuotedText = "@同事"
	if got := messageText(normalizeMessage(msg, testMentionNames...)); got != "" {
		t.Fatalf("empty mention-only quote became context: %q", got)
	}
}

func TestPrivateMessageMentionsRemainLiteral(t *testing.T) {
	msg := wecom.Message{ChatType: "single", Text: "正文 @Bot", QuotedText: "@同事"}
	if got := messageText(normalizeMessage(msg, testMentionNames...)); got != "正文 @Bot\n\n[引用消息，仅作背景]\n@同事" {
		t.Fatalf("private text changed: %q", got)
	}
}

func TestTrailingMentionDoesNotPolluteFileCommand(t *testing.T) {
	msg := wecom.Message{ChatType: "group", ChatID: "chat", Text: "/file report.pdf @Bot"}
	arg, ok := parseFileCommand(normalizeMessage(msg, testMentionNames...).Text)
	if !ok || arg != "report.pdf" {
		t.Fatalf("file argument contains mention: %q", arg)
	}
}

func TestMentionsAreFilteredBeforePlainHeadlessDelivery(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "fake-nekocode")
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"method":"initialize"'*)
      id=$(printf '%s' "$line" | grep -o '"request_id":"[^"]*"' | head -1 | cut -d'"' -f4)
      printf '{"type":"control_response","request_id":"%s","ok":true,"result":{"protocol_version":"nekocode-headless/3","session_id":"s-mention","model":{"provider":"openai","model":"test"},"methods":[]}}\n' "$id"
      continue ;;
  esac
  printf '%s\n' "$line" >> received.ndjson
done
`), 0700); err != nil {
		t.Fatal(err)
	}
	r := New(Options{BotNames: testMentionNames, Session: session.Options{Bin: bin}, WorkDirBase: filepath.Join(root, "work"), DataDir: filepath.Join(root, "data")}, nil)
	defer r.Close()
	msg := wecom.Message{ID: "mention-test", ChatType: "group", ChatID: "chat", Text: "分析 `@literal`，联系 dev@example.com @机器人", QuotedText: "@同事 引用说明 @机器人"}
	r.Dispatch(context.Background(), nil, "request", msg)
	workspace, err := r.messageDir(t.Context(), "chat", "")
	if err != nil {
		t.Fatal(err)
	}
	capture := filepath.Join(workspace, "received.ndjson")
	var raw []byte
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		raw, _ = os.ReadFile(capture)
		if bytes.HasSuffix(raw, []byte("\n")) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	var frame struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatalf("no headless input: %q %v", raw, err)
	}
	want := "分析 `@literal`，联系 dev@example.com\n\n[引用消息，仅作背景]\n引用说明"
	if frame.Content != want {
		t.Fatalf("unfiltered headless content: %q", frame.Content)
	}
}

func TestFilePathWithAtSurvivesMentionFiltering(t *testing.T) {
	for _, input := range []string{
		"/file @report.pdf @Bot",
		"@Bot /file @report.pdf @Bot",
		"  @Bot /file @report.pdf @Bot",
		"/file @report.pdf\u2005@Bot\u2005",
	} {
		msg := wecom.Message{ChatType: "group", ChatID: "chat", Text: input}
		arg, ok := parseFileCommand(normalizeMessage(msg, testMentionNames...).Text)
		if !ok || arg != "@report.pdf" {
			t.Errorf("input=%q arg=%q command=%v", input, arg, ok)
		}
	}
}
