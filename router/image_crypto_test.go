package router

import (
	"bytes"
	"strings"
	"testing"
)

func TestDecryptImageRoundTrip(t *testing.T) {
	key := mustTestKey(t)
	plain := bytes.Repeat([]byte("jsgf8s7hd9k2"), 100) // 1200 字节明文
	enc := encryptForTest(t, plain, key)

	got, err := decryptImage(enc, key)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("round trip mismatch: got %d bytes want %d", len(got), len(plain))
	}
}

func TestDecryptImageRejectsBadInputs(t *testing.T) {
	key := mustTestKey(t)
	enc := encryptForTest(t, []byte("hello world, hello wecom image"), key)

	if _, err := decryptImage(enc, ""); err == nil || !strings.Contains(err.Error(), "aeskey") {
		t.Fatalf("err = %v, want missing aeskey", err)
	}
	if _, err := decryptImage(enc, "not-base64!!"); err == nil {
		t.Fatal("want base64 decode error")
	}
	if _, err := decryptImage(enc[:15], key); err == nil {
		t.Fatal("want non-block-aligned size error")
	}
	// 错误密钥：解密结果几乎必然填充校验失败。
	if _, err := decryptImage(enc, mustTestKey(t)); err == nil {
		t.Fatal("want padding check failure with wrong key")
	}
}
