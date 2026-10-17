// 图片 CDN 文件的解密：企业微信智能机器人的图片/文件下载 url 指向的
// 内容是 AES-256-CBC 加密的，密钥随消息下发（image.aeskey，Base64 编码）。
// 详见 https://developer.work.weixin.qq.com/document/path/100719：
// IV 取解码后密钥的前 16 字节，数据 PKCS#7 填充至 32 字节的倍数。
package router

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"fmt"
)

// decryptImage 用消息自带的 Base64 aeskey 解密 CDN 下载的图片数据。
// 注意 PKCS#7 填充按 32 字节对齐，不能使用标准库按 16 字节块的去填充。
func decryptImage(data []byte, aesKeyB64 string) ([]byte, error) {
	if aesKeyB64 == "" {
		return nil, errors.New("image message missing aeskey")
	}
	if len(data) == 0 || len(data)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("encrypted image size %d not a multiple of %d", len(data), aes.BlockSize)
	}
	key, err := decodeAESKey(aesKeyB64)
	if err != nil {
		return nil, fmt.Errorf("decode image aeskey: %w", err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("image aeskey decodes to %d bytes, want 32", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(data))
	cipher.NewCBCDecrypter(block, key[:16]).CryptBlocks(plain, data)
	return stripPKCS7_32(plain)
}

// decodeAESKey 依次尝试标准与 URL-safe Base64（含/不含 padding）。
// 线上观察到 aeskey 可能带 -/_ 等字符，标准字母表会报 illegal base64 data。
func decodeAESKey(s string) ([]byte, error) {
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding,
		base64.URLEncoding, base64.RawURLEncoding,
	} {
		if key, err := enc.DecodeString(s); err == nil {
			return key, nil
		}
	}
	return nil, errors.New("not valid standard or URL-safe base64")
}

// stripPKCS7_32 去除按 32 字节对齐的 PKCS#7 填充（官方 SDK 约定），
// 并校验所有填充字节一致，密钥错误或数据损坏时报错而非输出坏图。
func stripPKCS7_32(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("empty plaintext")
	}
	pad := int(data[len(data)-1])
	if pad < 1 || pad > 32 || pad > len(data) {
		return nil, fmt.Errorf("invalid PKCS#7 padding value %d", pad)
	}
	for _, b := range data[len(data)-pad:] {
		if int(b) != pad {
			return nil, errors.New("invalid PKCS#7 padding bytes")
		}
	}
	return data[:len(data)-pad], nil
}
