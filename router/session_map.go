package router

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
)

const sessionMapFile = ".wecom-sessions.json" // chatID → session_id 映射

// sessionMapPath 返回 chatID → session_id 映射文件路径：优先数据目录，
// 否则退回工作区，都未配置则放当前目录。
func (r *Router) sessionMapPath() string {
	if r.opts.DataDir != "" {
		return filepath.Join(r.opts.DataDir, sessionMapFile)
	}
	return r.legacySessionMapPath()
}

// legacySessionMapPath is where the mapping lived before DataDir existed: the
// working area, or the process directory. It is still read to migrate older
// installations, and remains the write target when no DataDir is configured.
func (r *Router) legacySessionMapPath() string {
	switch {
	case r.opts.SharedWorkDir != "":
		return filepath.Join(r.opts.SharedWorkDir, sessionMapFile)
	case r.opts.WorkDirBase != "":
		return filepath.Join(r.opts.WorkDirBase, sessionMapFile)
	default:
		return sessionMapFile
	}
}

// readSessionMapLocked loads the mapping, migrating a pre-DataDir file on first
// use. Callers must hold persistMu.
//
// The path move must not lose conversations: an installation that upgrades
// still has its mapping beside the workspace, so it is copied into the data
// directory the first time it is read. The legacy file is left in place — if
// the migration is ever reverted, the original is still there.
func (r *Router) readSessionMapLocked() map[string]string {
	target := r.sessionMapPath()
	if data, err := os.ReadFile(target); err == nil {
		out := map[string]string{}
		if json.Unmarshal(data, &out) != nil {
			// A truncated file (a write interrupted by a crash, before writes
			// became atomic) must not be read as "no bindings": the next save
			// would then overwrite it and every chat→session link would be
			// lost. Refusing to parse keeps the file untouched on disk.
			log.Printf("[router] 会话映射 %s 无法解析，保持原样不覆盖（请人工检查）", target)
			return nil
		}
		return out
	} else if !os.IsNotExist(err) {
		log.Printf("[router] 读取会话映射失败: %v", err)
		return nil
	}
	if r.opts.DataDir == "" {
		return map[string]string{}
	}

	legacy := r.legacySessionMapPath()
	if legacy == target {
		return map[string]string{}
	}
	data, err := os.ReadFile(legacy)
	if os.IsNotExist(err) {
		return map[string]string{}
	}
	if err != nil {
		log.Printf("[router] 读取旧会话映射失败: %v", err)
		return nil
	}
	out := map[string]string{}
	if json.Unmarshal(data, &out) != nil {
		log.Printf("[router] 旧会话映射 %s 无法解析，跳过迁移", legacy)
		return nil
	}
	if len(out) == 0 {
		return out
	}
	// Persist the migrated copy so the next read comes from the new location.
	if err := r.saveSessionMapLocked(target, out); err != nil {
		log.Printf("[router] 迁移会话映射到 %s 失败: %v", target, err)
	} else {
		log.Printf("[router] 已迁移会话映射 %s → %s（%d 条）", legacy, target, len(out))
	}
	return out
}

// saveSessionMapLocked writes the map through a temporary file so a crash
// mid-write leaves either the old content or the new one, never a truncated
// mix. Callers must hold persistMu.
func (r *Router) saveSessionMapLocked(path string, m map[string]string) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, sessionMapFile+".tmp*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	// The rename below removes the temporary name; until then any failure has
	// to clean it up.
	defer func() { _ = os.Remove(tmpName) }()

	if err := writeAndSync(tmp, data); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// SessionBindings returns a fresh route-to-session snapshot from the durable map.
func (r *Router) SessionBindings() (map[string]string, error) {
	r.persistMu.Lock()
	defer r.persistMu.Unlock()
	m := r.readSessionMapLocked()
	if m == nil {
		return nil, errors.New("会话映射无法读取，请检查后重试")
	}
	return m, nil
}

// SessionOwners is used for history recovery. An empty owner marks a
// conflicting binding so neither exact nor legacy timestamp matching guesses.
func (r *Router) SessionOwners() map[string]string {
	byChat, _ := r.SessionBindings()
	owners := make(map[string]string, len(byChat))
	for chatID, sessionID := range byChat {
		if sessionID == "" {
			continue
		}
		if _, exists := owners[sessionID]; exists {
			owners[sessionID] = ""
		} else {
			owners[sessionID] = chatID
		}
	}
	return owners
}

// BoundSession returns the durable route binding even when the observation
// index has no rows (for example after restoring an old installation).
func (r *Router) BoundSession(key string) (string, error) { return r.loadSessionID(key) }

func (r *Router) loadSessionID(chatID string) (string, error) {
	m, err := r.SessionBindings()
	return m[chatID], err
}

// saveSessionID 记录（或传空清除）chatID 的 session_id。
func (r *Router) saveSessionID(chatID, id string) {
	r.persistMu.Lock()
	defer r.persistMu.Unlock()
	path := r.sessionMapPath()
	m := r.readSessionMapLocked()
	if m == nil {
		// The file could not be parsed. Writing would replace every existing
		// binding with this one entry, so refuse: an unreadable map is a
		// problem to fix by hand, not a reason to drop the history of every
		// other chat.
		log.Printf("[router] 会话映射不可读，跳过本次写入（%s → %s）", chatID, id)
		return
	}
	if id == "" {
		delete(m, chatID)
	} else {
		m[chatID] = id
	}
	if err := r.saveSessionMapLocked(path, m); err != nil {
		log.Printf("[router] persist session map: %v", err)
	}
}

// writeAndSync closes the temporary file on every path and preserves the first
// failure, so incomplete data can never be renamed over a valid session map.
func writeAndSync(f interface {
	io.Writer
	Sync() error
	Close() error
}, data []byte) error {
	n, err := f.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}
