package router

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log"
	"nekodispatch/wecom"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// saveImages downloads attachments in order and returns absolute paths inside
// the conversation's managed attachment directory for headless image blocks.
// With no attachments it returns nil.
func (r *Router) saveImages(ctx context.Context, chatID, messageID string, images []wecom.Image) ([]string, error) {
	var paths []string
	for i, image := range images {
		imageID := messageID
		if len(images) > 1 && imageID != "" {
			imageID = fmt.Sprintf("%s-%d", imageID, i+1)
		}
		path, err := r.saveImage(ctx, chatID, imageID, image)
		if err != nil {
			return nil, fmt.Errorf("image %d/%d: %w", i+1, len(images), err)
		}
		paths = append(paths, path)
	}
	return paths, nil
}

// saveImage 下载 CDN 图片到会话附件目录 images/ 下，返回该图片的绝对路径。
func (r *Router) saveImage(ctx context.Context, chatID, imageID string, image wecom.Image) (string, error) {
	base, err := r.attachmentDir(chatID)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := root.MkdirAll("images", 0700); err != nil {
		return "", err
	}
	dir, err := root.OpenRoot("images")
	if err != nil {
		return "", err
	}
	defer dir.Close()
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return -1 // 剔除路径分隔符等非预期字符，防止 imageID 逃出 images/ 目录
	}, imageID)
	if name == "" {
		name = fmt.Sprintf("img-%d", time.Now().UnixNano())
	}
	rel := filepath.Join("images", name+".jpg")

	// Bound the complete download, including a response body that stops arriving.
	download, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(download, http.MethodGet, image.URL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; nekodispatch/1.0)")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("image download: HTTP %d", resp.StatusCode)
	}
	// NekoCode limits the plaintext. WeCom adds up to 32 bytes of padding.
	const maxImageBytes = 20 << 20
	const maxEncryptedBytes = maxImageBytes + 32
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxEncryptedBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxEncryptedBytes {
		return "", errors.New("image exceeds 20 MiB limit")
	}
	if len(data) == 0 {
		return "", errors.New("image download: empty body")
	}
	// CDN 上的图片是 AES-256-CBC 加密的，用消息自带的 aeskey 解密。
	plain, err := decryptImage(data, image.AESKey)
	if err != nil {
		return "", fmt.Errorf("decrypt image: %w", err)
	}
	if len(plain) > maxImageBytes {
		return "", errors.New("image exceeds 20 MiB limit")
	}
	// Publish a completed regular file without opening a previous destination.
	tmpName := ".download-" + rand.Text()
	tmp, err := dir.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	defer dir.Remove(tmpName)
	_, err = tmp.Write(plain)
	closeErr := tmp.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if err := dir.Rename(tmpName, filepath.Base(rel)); err != nil {
		return "", err
	}
	fullPath := filepath.Join(base, rel)
	log.Printf("[router] image saved for %s: %s (%d bytes, decrypted)", chatID, fullPath, len(plain))
	return fullPath, nil
}
