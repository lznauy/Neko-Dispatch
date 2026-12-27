package router

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekodispatch/wecom"
)

func TestSaveImageDownloadsIntoAttachmentDir(t *testing.T) {
	plain := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x01, 0x02, 0x03, 0x04}
	key := mustTestKey(t)
	payload := encryptForTest(t, plain, key)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	work := t.TempDir()
	dataDir := t.TempDir()
	r := &Router{opts: Options{WorkDirBase: work, DataDir: dataDir}}

	gotPath, err := r.saveImage(context.Background(), "chat-1", "m-1", wecom.Image{URL: server.URL, AESKey: key})
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(dataDir, "attachments", "chat-1", "images", "m-1.jpg")
	if gotPath != wantPath {
		t.Fatalf("path = %q, want %q", gotPath, wantPath)
	}
	data, err := os.ReadFile(gotPath)
	if err != nil {
		t.Fatalf("stored file missing: %v", err)
	}
	if string(data) != string(plain) {
		t.Fatalf("stored file not decrypted to original: %d bytes", len(data))
	}
	if entries, err := os.ReadDir(work); err != nil || len(entries) != 0 {
		t.Fatalf("workspace was polluted by wecom image: entries=%v err=%v", entries, err)
	}

	// Re-delivery publishes a complete replacement. A reader of the original
	// file keeps its original contents even if the CDN response changes.
	old, err := os.Open(gotPath)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	secondPayload := encryptForTest(t, []byte("second"), key)
	retry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(secondPayload) }))
	defer retry.Close()
	if _, err := r.saveImage(t.Context(), "chat-1", "m-1", wecom.Image{URL: retry.URL, AESKey: key}); err != nil {
		t.Fatal(err)
	}
	original, err := io.ReadAll(old)
	if err != nil || !bytes.Equal(original, plain) {
		t.Fatalf("previous image was overwritten: %v", err)
	}

	// A message without ID falls back to a unique timestamped name.
	gotPath2, err := r.saveImage(context.Background(), "chat-1", "", wecom.Image{URL: server.URL, AESKey: key})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath2 == gotPath {
		t.Fatalf("second image reused the first path: %q", gotPath2)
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
	r := &Router{opts: Options{WorkDirBase: t.TempDir(), DataDir: base}}
	// 恶意 ID 尝试逃出 images/ 目录。
	gotPath, err := r.saveImage(context.Background(), "chat-1", "../../evil", wecom.Image{URL: server.URL, AESKey: key})
	if err != nil {
		t.Fatal(err)
	}
	imagesDir := filepath.Join(base, "attachments", "chat-1", "images")
	rel, err := filepath.Rel(imagesDir, gotPath)
	if err != nil || !filepath.IsLocal(rel) || strings.Contains(rel, "..") {
		t.Fatalf("path escaped images dir: %q", gotPath)
	}
	if _, err := os.Stat(gotPath); err != nil {
		t.Fatalf("sanitized file missing: %v", err)
	}
	// 逃逸目标位置不应存在文件。
	if _, err := os.Stat(filepath.Join(base, "evil.jpg")); !os.IsNotExist(err) {
		t.Fatalf("file escaped images dir: %v", err)
	}
}

func TestSaveImageRejectsOversized(t *testing.T) {
	oversize := make([]byte, (20<<20)+33)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(oversize)
	}))
	defer server.Close()

	r := &Router{opts: Options{WorkDirBase: t.TempDir(), DataDir: t.TempDir()}}
	_, err := r.saveImage(context.Background(), "chat-1", "m-big", wecom.Image{URL: server.URL})
	if err == nil || !strings.Contains(err.Error(), "20 MiB") {
		t.Fatalf("err = %v, want size-limit rejection", err)
	}
	// No truncated file may survive the rejection.
	if _, statErr := os.Stat(filepath.Join(r.opts.DataDir, "attachments", "chat-1", "images")); statErr == nil {
		if entries, _ := os.ReadDir(filepath.Join(r.opts.DataDir, "attachments", "chat-1", "images")); len(entries) != 0 {
			t.Fatalf("truncated files left behind: %d", len(entries))
		}
	}
}

func TestSaveImageUsesDecryptedSizeLimit(t *testing.T) {
	key := mustTestKey(t)
	for _, size := range []int{20 << 20, (20 << 20) + 1} {
		payload := encryptForTest(t, make([]byte, size), key)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(payload)
		}))
		r := &Router{opts: Options{WorkDirBase: t.TempDir(), DataDir: t.TempDir()}}
		_, err := r.saveImage(t.Context(), "chat", "boundary", wecom.Image{URL: server.URL, AESKey: key})
		server.Close()
		if (err == nil) != (size == 20<<20) {
			t.Fatalf("size %d: %v", size, err)
		}
	}
}

func TestSaveImageSurfacesHTTPFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer server.Close()

	r := &Router{opts: Options{WorkDirBase: t.TempDir(), DataDir: t.TempDir()}}
	_, err := r.saveImage(context.Background(), "chat-1", "m-500", wecom.Image{URL: server.URL, AESKey: mustTestKey(t)})
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("err = %v, want HTTP status surfacing", err)
	}
}
