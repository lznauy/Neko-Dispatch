package router

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"wecom-bot/wecom"
)

// workDir 返回并确保会话独立工作目录存在。
func (r *Router) workDir(chatID string) string {
	if r.opts.WorkDirBase == "" {
		return ""
	}
	dir := fmt.Sprintf("%s/%s", r.opts.WorkDirBase, chatID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("[router] create workdir %s: %v", dir, err)
		return ""
	}
	return dir
}

// dirFor 返回会话的工作目录（不创建）：共享工作区优先，其次按群子目录；
// 都未配置时回退进程当前目录（与 sessionFor 的 opts.Dir 为空继承 cwd 一致）。
func (r *Router) dirFor(chatID string) string {
	if r.opts.SharedWorkDir != "" {
		return r.opts.SharedWorkDir
	}
	if dir := r.workDir(chatID); dir != "" {
		return dir
	}
	cwd, err := os.Getwd()
	if err != nil {
		log.Printf("[router] getwd: %v", err)
		return "."
	}
	return cwd
}

// parseFileCommand 解析 "/file [路径]" 命令（@机器人 前缀已在 Dispatch 剥离，
// 故要求命令位于文本开头，避免把提及该命令的普通对话误判为文件请求）。
// 返回 arg 为空表示 "/file" 不带参数。
func parseFileCommand(text string) (arg string, ok bool) {
	rest, ok := strings.CutPrefix(text, "/file")
	if !ok {
		return "", false
	}
	if rest != "" && !strings.HasPrefix(rest, " ") && !strings.HasPrefix(rest, "\t") {
		return "", false // 避免误匹配 "/filexxx" 之类文本
	}
	return strings.TrimSpace(rest), true
}

// sendFile 把工作区文件上传并发送到会话。
func (r *Router) sendFile(ctx context.Context, sender *wecom.Client, reqID, chatID, arg string) {
	base := r.dirFor(chatID)
	if arg == "" {
		_ = sender.ReplyText(ctx, reqID, "工作目录: "+base)
		return
	}
	full := filepath.Clean(arg)
	if !filepath.IsAbs(full) {
		full = filepath.Join(filepath.Clean(base), full)
	}
	// 只允许访问工作目录内的文件，禁止越界。
	if full != filepath.Clean(base) && !strings.HasPrefix(full, filepath.Clean(base)+string(os.PathSeparator)) {
		_ = sender.ReplyText(ctx, reqID, "只能发送工作区内的文件。")
		return
	}
	info, err := os.Stat(full)
	if err != nil {
		_ = sender.ReplyText(ctx, reqID, "文件不存在: "+arg)
		return
	}
	if info.IsDir() {
		_ = sender.ReplyText(ctx, reqID, "不能发送目录: "+arg)
		return
	}
	data, err := os.ReadFile(full)
	if err != nil {
		_ = sender.ReplyText(ctx, reqID, "读取失败: "+err.Error())
		return
	}
	_ = sender.ReplyText(ctx, reqID, "文件上传中…")
	mediaID, err := sender.UploadMedia(ctx, "file", filepath.Base(full), data)
	if err != nil {
		log.Printf("[router] upload %s: %v", full, err)
		_ = sender.SendMarkdown(ctx, chatID, "文件上传失败: "+err.Error())
		return
	}
	if err := sender.SendFile(ctx, chatID, mediaID); err != nil {
		log.Printf("[router] send file to %s: %v", chatID, err)
		_ = sender.SendMarkdown(ctx, chatID, "文件发送失败: "+err.Error())
		return
	}
	log.Printf("[router] file sent to %s: %s (%d bytes)", chatID, full, len(data))
}
