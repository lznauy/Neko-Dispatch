package router

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"wecom-bot/wecom"
)

// saveImages downloads attachments in order and returns workspace-relative
// paths for headless image blocks. With no attachments it returns nil.
func (r *Router) saveImages(ctx context.Context, chatID, messageID string, images []wecom.Image) ([]string, error) {
	var paths []string
	for i, image := range images {
		imageID := messageID
		if len(images) > 1 && imageID != "" {
			imageID = fmt.Sprintf("%s-%d", imageID, i+1)
		}
		rel, err := r.saveImage(ctx, chatID, imageID, image)
		if err != nil {
			return nil, fmt.Errorf("image %d/%d: %w", i+1, len(images), err)
		}
		paths = append(paths, rel)
	}
	return paths, nil
}

// saveImage 下载 CDN 图片到会话工作区 images/ 下，返回相对工作区的路径。
func (r *Router) saveImage(ctx context.Context, chatID, imageID string, image wecom.Image) (string, error) {
	base := r.dirFor(chatID)
	dir := filepath.Join(base, "images")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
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
	full := filepath.Join(base, rel)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, image.URL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; wecom-bot/1.0)")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("image download: HTTP %d", resp.StatusCode)
	}
	// Read one byte past the cap so oversized images are detected instead of
	// being silently truncated into a corrupt file.
	data, err := io.ReadAll(io.LimitReader(resp.Body, 20<<20+1))
	if err != nil {
		return "", err
	}
	if len(data) > 20<<20 {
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
	if err := os.WriteFile(full, plain, 0o644); err != nil {
		return "", err
	}
	log.Printf("[router] image saved for %s: %s (%d bytes, decrypted)", chatID, rel, len(plain))
	return rel, nil
}
