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

// dispatchImage 处理图片消息：CDN 链接短时效，先落盘到会话工作区的
// images/ 子目录，再以相对路径随 image block 发给 headless 子进程
// （headless 端约束图片必须在 cwd 之内，群工作区正符合该约定）。
func (r *Router) dispatchImage(ctx context.Context, sender *wecom.Client, reqID, chatID string, msg wecom.Message) {
	if chatID == "" || msg.ImageURL == "" {
		return
	}
	log.Printf("[router] image message: chat=%s from=%s", chatID, msg.FromUserID)
	caption := msg.Text
	// 群图 caption 与文本消息一致地剥离 @机器人 前缀。
	if msg.IsGroup() && strings.HasPrefix(caption, "@") {
		body := strings.TrimPrefix(caption, "@")
		if i := strings.IndexAny(body, " \t\n"); i >= 0 {
			caption = strings.TrimLeft(body[i+1:], " \t")
		} else {
			caption = ""
		}
	}
	log.Printf("[router] image caption: %q", truncateLog(caption))

	sess, err := r.sessionFor(ctx, chatID)
	if err != nil {
		log.Printf("[router] session for %s: %v", chatID, err)
		_ = sender.ReplyText(ctx, reqID, "会话创建失败: "+err.Error())
		return
	}
	rel, err := r.saveImage(ctx, chatID, msg)
	if err != nil {
		log.Printf("[router] download image for %s: %v", chatID, err)
		_ = sender.ReplyText(ctx, reqID, "图片下载失败，请重发。")
		return
	}
	if err := sess.SendImage(msg.ID, caption, []string{rel}); err != nil {
		log.Printf("[router] send image to session %s: %v", chatID, err)
		_ = sender.SendMarkdown(ctx, chatID, "会话已断开，请重新发送消息。")
		r.dropSession(chatID, sess)
	}
}

// saveImage 下载 CDN 图片到会话工作区 images/ 下，返回相对工作区的路径。
func (r *Router) saveImage(ctx context.Context, chatID string, msg wecom.Message) (string, error) {
	base := r.dirFor(chatID)
	dir := filepath.Join(base, "images")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return -1 // 剔除路径分隔符等非预期字符，防止 msg.ID 逃出 images/ 目录
	}, msg.ID)
	if name == "" {
		name = fmt.Sprintf("img-%d", time.Now().UnixNano())
	}
	rel := filepath.Join("images", name+".jpg")
	full := filepath.Join(base, rel)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, msg.ImageURL, nil)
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
	plain, err := decryptImage(data, msg.ImageAESKey)
	if err != nil {
		return "", fmt.Errorf("decrypt image: %w", err)
	}
	if err := os.WriteFile(full, plain, 0o644); err != nil {
		return "", err
	}
	log.Printf("[router] image saved for %s: %s (%d bytes, decrypted)", chatID, rel, len(plain))
	return rel, nil
}
