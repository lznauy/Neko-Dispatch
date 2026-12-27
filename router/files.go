package router

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"nekodispatch/cards"
	"nekodispatch/internal/platform"
	"nekodispatch/wecom"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// WorkspacePath also serves the dashboard preview. Looking up a path never creates it.
func (r *Router) WorkspacePath(c cards.Card) (path string, perTask bool, err error) {
	if c.Project != nil {
		return c.Project.Path, false, nil
	}
	base, perTask := r.DefaultWorkspace()
	if c.Source == cards.External {
		base, perTask = c.Workspace, true
	} else if c.LegacyCWD != "" && r.opts.WorkDirBase == "" && r.opts.SharedWorkDir == "" {
		return c.LegacyCWD, false, nil
	}
	if base == "" {
		return "", false, errors.New("工作区目录未配置")
	}
	base, err = filepath.Abs(base)
	if err != nil || !perTask {
		return base, perTask, err
	}
	key := c.Key
	if !filepath.IsLocal(key) || key == "." || strings.ContainsAny(key, `/\`) {
		return "", false, errors.New("无效的工作区标识")
	}
	if len(key) > 240 {
		key = fmt.Sprintf("route-%x", sha256.Sum256([]byte(key)))
	}
	return filepath.Join(base, key), true, nil
}

// Legacy backfills also marked explicitly shared directories as task-private.
func (r *Router) repairWorkspaceOrigin(ctx context.Context, c cards.Card) error {
	w := c.Project
	c.Project = nil
	path, perTask, err := r.WorkspacePath(c)
	if err != nil {
		return nil
	}
	if perTask && (w.Origin == "default" || w.Name != filepath.Base(w.Path)) {
		return nil
	}
	if !perTask && w.Origin == "custom" {
		return nil
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != w.Path {
		return nil
	}
	return r.opts.Cards.RepairWorkspaceOrigin(ctx, w.ID, perTask)
}

// BackfillWorkspaces runs after historical routes are imported and before
// workers start. Resolve paths without creating the lazy per-task directories.
func (r *Router) BackfillWorkspaces(ctx context.Context) error {
	reg := r.opts.Cards
	tasks, err := reg.List(ctx)
	if err != nil {
		return err
	}
	for _, c := range tasks {
		if c.Deleting {
			continue
		}
		if c.Project != nil {
			if err := r.repairWorkspaceOrigin(ctx, c); err != nil {
				return err
			}
			continue
		}
		path, perTask, err := r.WorkspacePath(c)
		if err != nil {
			log.Printf("[router] 跳过任务工作区登记 %q: %v", c.Key, err)
			continue
		}
		if perTask {
			// cardDir requires a real leaf directory under its task root. Do not
			// promote a symlink or file that worker startup would have rejected.
			info, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil || !info.IsDir() {
				log.Printf("[router] 跳过不可用的任务目录 %q", path)
				continue
			}
		}
		if err := reg.BackfillWorkspace(ctx, c, path, perTask); err != nil {
			if errors.Is(err, cards.ErrWorkspace) {
				log.Printf("[router] 跳过任务工作区登记 %q: %v", c.Key, err)
				continue
			}
			return err
		}
	}
	return reg.PruneDefaultWorkspaces(ctx)
}

// cardDir prepares the same directory for workers and attachments.
func (r *Router) cardDir(c cards.Card) (string, error) {
	path, perTask, err := r.WorkspacePath(c)
	if err != nil {
		return "", err
	}
	if !perTask {
		if c.Project != nil {
			return path, c.Project.CheckDirectory()
		}
		info, err := os.Stat(path)
		if err != nil || !info.IsDir() {
			return "", errors.New("工作区目录不可用")
		}
		return path, nil
	}
	perm := os.FileMode(0700)
	if c.Source != cards.External && r.opts.WorkDirBase != "" {
		perm = 0755 // Preserve the configured per-task directory's existing creation mode.
	}
	base, key := filepath.Dir(path), filepath.Base(path)
	if err := os.MkdirAll(base, perm); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := root.Mkdir(key, perm); err != nil && !os.IsExist(err) {
		return "", err
	}
	info, err := root.Lstat(key)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("工作区不是目录")
	}
	return path, nil
}

// A /file command can arrive before the first task-creating message.
func (r *Router) messageDir(ctx context.Context, key, workspaceID string) (string, error) {
	c := cards.Card{Key: key}
	if reg := r.opts.Cards; reg != nil {
		existing, err := reg.Lookup(ctx, key)
		switch {
		case err == nil:
			return r.cardDir(existing)
		case !errors.Is(err, sql.ErrNoRows):
			return "", err
		case workspaceID != "":
			w, err := reg.SourceWorkspace(ctx, workspaceID)
			if err != nil {
				return "", err
			}
			c.Project = &w
		}
	}
	return r.cardDir(c)
}

// DefaultWorkspace describes where a new, unbound task will run without creating it.
func (r *Router) DefaultWorkspace() (base string, perTask bool) {
	if r.opts.SharedWorkDir != "" {
		return r.opts.SharedWorkDir, false
	}
	if r.opts.WorkDirBase != "" {
		return r.opts.WorkDirBase, true
	}
	data := r.opts.DataDir
	if data == "" {
		data = platform.DataDir()
	}
	return filepath.Join(data, "workspaces"), true
}

func (r *Router) attachmentRoot() (string, error) {
	data := r.opts.DataDir
	if data == "" {
		data = platform.DataDir()
	}
	return filepath.Abs(filepath.Join(data, "attachments"))
}

func attachmentRouteKey(route string) (string, error) {
	if !filepath.IsLocal(route) || route == "." || strings.ContainsAny(route, `/\`) {
		return "", errors.New("无效的附件目录标识")
	}
	if len(route) > 240 {
		return fmt.Sprintf("route-%x", sha256.Sum256([]byte(route))), nil
	}
	return route, nil
}

// attachmentDir prepares a per-conversation attachment directory under DataDir,
// isolated from the worker workspace so uploads never pollute project files.
func (r *Router) attachmentDir(route string) (string, error) {
	base, err := r.attachmentRoot()
	if err != nil {
		return "", err
	}
	key, err := attachmentRouteKey(route)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(base, 0700); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := root.Mkdir(key, 0700); err != nil && !os.IsExist(err) {
		return "", err
	}
	info, err := root.Lstat(key)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("附件路径不是目录")
	}
	return filepath.Join(base, key), nil
}

func (r *Router) removeAttachmentDir(route string) error {
	base, err := r.attachmentRoot()
	if err != nil {
		return err
	}
	key, err := attachmentRouteKey(route)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat(key)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("附件路径不是目录")
	}
	return root.RemoveAll(key)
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

func readWorkspaceFile(base, arg string) ([]byte, error) {
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	name := filepath.Clean(arg)
	if filepath.IsAbs(name) {
		absBase, err := filepath.Abs(base)
		if err != nil {
			return nil, err
		}
		name, err = filepath.Rel(absBase, name)
		if err != nil {
			return nil, err
		}
	}
	if !filepath.IsLocal(name) {
		return nil, fmt.Errorf("只能发送工作区内的文件")
	}
	// Inspect the open descriptor and cap the actual stream too: files can
	// change between lookup and read. A FIFO must never block this handler.
	info, err := root.Stat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("只能发送常规文件")
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("只能发送常规文件")
	}
	if info.Size() > wecom.MaxMediaBytes {
		return nil, fmt.Errorf("文件超过 %d MiB", wecom.MaxMediaBytes>>20)
	}
	data, err := io.ReadAll(io.LimitReader(f, wecom.MaxMediaBytes+1))
	if len(data) > wecom.MaxMediaBytes {
		return nil, fmt.Errorf("文件超过 %d MiB", wecom.MaxMediaBytes>>20)
	}
	return data, err
}

// sendFile 把工作区文件上传并发送到会话。
func (r *Router) sendFile(ctx context.Context, sender *wecom.Client, reqID, key, chatID, arg, workspaceID string) {
	base, err := r.messageDir(ctx, key, workspaceID)
	if err != nil {
		_ = sender.ReplyText(ctx, reqID, "工作目录不可用")
		return
	}
	if arg == "" {
		_ = sender.ReplyText(ctx, reqID, "工作目录: "+base)
		return
	}
	data, err := readWorkspaceFile(base, arg)
	if err != nil {
		_ = sender.ReplyText(ctx, reqID, "读取失败: "+err.Error())
		return
	}
	_ = sender.ReplyText(ctx, reqID, "文件上传中…")
	mediaID, err := sender.UploadMedia(ctx, "file", filepath.Base(arg), data)
	if err != nil {
		log.Printf("[router] upload %s: %v", arg, err)
		_ = sender.SendMarkdown(ctx, chatID, "文件上传失败: "+err.Error())
		return
	}
	if err := sender.SendFile(ctx, chatID, mediaID); err != nil {
		log.Printf("[router] send file to %s: %v", chatID, err)
		_ = sender.SendMarkdown(ctx, chatID, "文件发送失败: "+err.Error())
		return
	}
	log.Printf("[router] file sent to %s: %s (%d bytes)", chatID, arg, len(data))
}
