package router

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wecom-bot/wecom"
)

func TestSaveImageDownloadsIntoWorkspace(t *testing.T) {
	plain := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x01, 0x02, 0x03, 0x04}
	key := mustTestKey(t)
	payload := encryptForTest(t, plain, key)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	base := t.TempDir()
	r := &Router{opts: Options{WorkDirBase: base}}

	rel, err := r.saveImage(context.Background(), "chat-1", wecom.Message{ID: "m-1", ImageURL: server.URL, ImageAESKey: key})
	if err != nil {
		t.Fatal(err)
	}
	if rel != filepath.Join("images", "m-1.jpg") {
		t.Fatalf("rel = %q", rel)
	}
	data, err := os.ReadFile(filepath.Join(base, "chat-1", rel))
	if err != nil {
		t.Fatalf("stored file missing: %v", err)
	}
	if string(data) != string(plain) {
		t.Fatalf("stored file not decrypted to original: %d bytes", len(data))
	}

	// A message without ID falls back to a unique timestamped name.
	rel2, err := r.saveImage(context.Background(), "chat-1", wecom.Message{ImageURL: server.URL, ImageAESKey: key})
	if err != nil {
		t.Fatal(err)
	}
	if rel2 == rel {
		t.Fatalf("second image reused the first path: %q", rel2)
	}
}

// mustTestKey 生成 Base64 编码的 32 字节测试密钥。
func mustTestKey(t *testing.T) string {
	t.Helper()
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

// encryptForTest 按企业微信约定加密：AES-256-CBC，IV 取 key 前 16 字节，
// PKCS#7 填充至 32 字节的倍数。
func encryptForTest(t *testing.T, plain []byte, keyB64 string) []byte {
	t.Helper()
	key, _ := base64.StdEncoding.DecodeString(keyB64)
	pad := 32 - len(plain)%32
	if pad == 0 {
		pad = 32
	}
	buf := make([]byte, 0, len(plain)+pad)
	buf = append(buf, plain...)
	for i := 0; i < pad; i++ {
		buf = append(buf, byte(pad))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]byte, len(buf))
	cipher.NewCBCEncrypter(block, key[:16]).CryptBlocks(out, buf)
	return out
}

func TestSaveImageSanitizesMessageID(t *testing.T) {
	key := mustTestKey(t)
	payload := encryptForTest(t, []byte{0x01}, key)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	base := t.TempDir()
	r := &Router{opts: Options{WorkDirBase: base}}
	// 恶意 ID 尝试逃出 images/ 目录。
	rel, err := r.saveImage(context.Background(), "chat-1", wecom.Message{ID: "../../evil", ImageURL: server.URL, ImageAESKey: key})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rel, "..") || filepath.IsAbs(rel) {
		t.Fatalf("rel escaped images dir: %q", rel)
	}
	if _, err := os.Stat(filepath.Join(base, "chat-1", rel)); err != nil {
		t.Fatalf("sanitized file missing: %v", err)
	}
	// 逃逸目标位置不应存在文件。
	if _, err := os.Stat(filepath.Join(base, "evil.jpg")); !os.IsNotExist(err) {
		t.Fatalf("file escaped images dir: %v", err)
	}
}

func TestSaveImageRejectsOversized(t *testing.T) {
	oversize := make([]byte, 20<<20+2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(oversize)
	}))
	defer server.Close()

	r := &Router{opts: Options{WorkDirBase: t.TempDir()}}
	_, err := r.saveImage(context.Background(), "chat-1", wecom.Message{ID: "m-big", ImageURL: server.URL})
	if err == nil || !strings.Contains(err.Error(), "20 MiB") {
		t.Fatalf("err = %v, want size-limit rejection", err)
	}
	// No truncated file may survive the rejection.
	if _, statErr := os.Stat(filepath.Join(r.opts.WorkDirBase, "chat-1", "images")); statErr == nil {
		if entries, _ := os.ReadDir(filepath.Join(r.opts.WorkDirBase, "chat-1", "images")); len(entries) != 0 {
			t.Fatalf("truncated files left behind: %d", len(entries))
		}
	}
}

func TestSaveImageSurfacesHTTPFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer server.Close()

	r := &Router{opts: Options{WorkDirBase: t.TempDir()}}
	_, err := r.saveImage(context.Background(), "chat-1", wecom.Message{ID: "m-500", ImageURL: server.URL, ImageAESKey: mustTestKey(t)})
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("err = %v, want HTTP status surfacing", err)
	}
}
