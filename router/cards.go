package router

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"nekodispatch/cards"
	"nekodispatch/session"
)

// ImportCards gives existing IM routes a durable identity before serving traffic.
func (r *Router) ImportCards(ctx context.Context) error {
	keys := map[string]bool{}
	// Keep the catalog accessible for repair when the separate map is unreadable.
	bindings, _ := r.SessionBindings()
	for key, sid := range bindings {
		if sid != "" {
			keys[key] = true
		}
	}
	if r.store != nil {
		old, err := r.store.CardKeys(ctx)
		if err != nil {
			return err
		}
		for _, key := range old {
			keys[key] = true
		}
	}
	if len(keys) == 0 {
		return nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	for key := range keys {
		if _, err := r.opts.Cards.ImportGroup(ctx, key, cwd); err != nil {
			return err
		}
	}
	return nil
}

// DeleteCard fences the route before draining its workers. The durable marker
// keeps the exact target and prevents fresh input even if cleanup is interrupted.
func (r *Router) DeleteCard(ctx context.Context, key, id, expectedSession string) error {
	reg := r.opts.Cards
	if reg == nil || r.store == nil {
		return errors.New("任务存储暂不可用")
	}
	r.mu.Lock()
	c, err := reg.Lookup(ctx, key)
	if err != nil || c.ID != id {
		r.mu.Unlock()
		return errors.New("任务已变更，请刷新")
	}
	if r.deleting[c.Key] {
		r.mu.Unlock()
		return errors.New("正在删除任务")
	}
	targets := map[string]string{}
	if c.Deleting {
		err = json.Unmarshal([]byte(c.DeleteTarget), &targets)
	} else {
		var threads []cards.Conversation
		threads, err = reg.Conversations(ctx, c)
		for _, thread := range threads {
			if err != nil {
				break
			}
			if thread.Deleting {
				err = errors.New("请先完成该对话的删除")
				break
			}
			targets[thread.Key], err = r.deleteTarget(ctx, thread.Key)
		}
		if err == nil && targets[key] != expectedSession {
			err = errors.New("会话已变化，请刷新后再删除")
		}
		if err == nil {
			var data []byte
			data, err = json.Marshal(targets)
			if err == nil {
				err = reg.MarkDeleting(ctx, id, string(data))
			}
		}
	}
	if err != nil {
		r.mu.Unlock()
		return err
	}
	return r.cleanDeletedRoutes(ctx, c, targets, func() error { return reg.FinishDelete(ctx, id) })
}

// Caller owns mu. Release it while stopping workers; the persistent markers
// fence their routes, and the in-memory flag serializes deletions per task.
func (r *Router) cleanDeletedRoutes(ctx context.Context, c cards.Card, targets map[string]string, finish func() error) error {
	r.deleting[c.Key] = true
	var workers []*session.Session
	for route := range targets {
		for s := range r.workers[route] {
			workers = append(workers, s)
		}
		delete(r.sessions, route)
	}
	r.mu.Unlock()
	defer func() { r.mu.Lock(); delete(r.deleting, c.Key); r.mu.Unlock() }()
	for _, s := range workers {
		s.Close()
		s.Wait()
	}
	if err := r.store.Flush(ctx); err != nil {
		return err
	}
	for route, target := range targets {
		if target != "" {
			if err := r.deleteSaved(ctx, target); err != nil {
				return err
			}
		}
		if err := r.store.DeleteCardHistory(ctx, route); err != nil {
			return err
		}
		if err := r.removeAttachmentDir(route); err != nil {
			return err
		}
	}
	if err := r.forgetDeleted(targets); err != nil {
		return err
	}
	return finish()
}

func (r *Router) DeleteConversation(ctx context.Context, key, id, expected string) error {
	reg := r.opts.Cards
	if reg == nil || r.store == nil {
		return errors.New("对话存储不可用")
	}
	r.mu.Lock()
	c, err := reg.Lookup(ctx, key)
	if err != nil || c.ID != id || c.Source != cards.Dashboard || c.Deleting || r.deleting[c.Key] {
		r.mu.Unlock()
		return errors.New("对话已变更或正在删除，请刷新")
	}
	target, pending, err := reg.PendingConversationDelete(ctx, key, id)
	if err == nil && !pending {
		err = r.requireOtherConversation(ctx, c, key)
	}
	if err == nil && !pending {
		target, err = r.deleteTarget(ctx, key)
		if err == nil && target != expected {
			err = errors.New("会话已变化，请刷新后再删除")
		}
		if err == nil {
			err = reg.MarkConversationDelete(ctx, key, id, target)
		}
	}
	if err != nil {
		r.mu.Unlock()
		return err
	}
	return r.cleanDeletedRoutes(ctx, c, map[string]string{key: target}, func() error { return reg.FinishConversationDelete(ctx, c, key) })
}

// Caller holds the task lock. Pending deletions cannot serve as the surviving
// conversation, including when a second tab submits a stale deletion request.
func (r *Router) requireOtherConversation(ctx context.Context, c cards.Card, key string) error {
	threads, err := r.opts.Cards.Conversations(ctx, c)
	if err != nil {
		return err
	}
	for _, thread := range threads {
		if thread.Key != key && !thread.Deleting {
			return nil
		}
	}
	return errors.New("每个任务至少保留一段对话，请先新建对话")
}

func (r *Router) forgetDeleted(targets map[string]string) error {
	r.persistMu.Lock()
	defer r.persistMu.Unlock()
	m := r.readSessionMapLocked()
	if m == nil {
		return errors.New("会话映射无法读取")
	}
	for key, target := range targets {
		if m[key] != "" && m[key] != target {
			return errors.New("会话映射已变化，请检查")
		}
		delete(m, key)
	}
	return r.saveSessionMapLocked(r.sessionMapPath(), m)
}

func (r *Router) deleteSaved(ctx context.Context, target string) error {
	_, err := r.sessionDirectoryMissing(target)
	if err != nil {
		return err
	}
	if err = session.DeleteSaved(ctx, r.opts.Session, target); err != nil {
		return err
	}
	missing, err := r.sessionDirectoryMissing(target)
	if err == nil && !missing {
		err = errors.New("NekoCode 未移除目标会话目录")
	}
	return err
}

// Serialize the preference change with new submissions. The next send uses
// sessionWithPolicy to resume the same history with the selected role.
func (r *Router) ChangeRole(ctx context.Context, key, id string, role cards.AgentRole) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.submissions[key] > 0 {
		return errors.New("本轮结束后可切换角色")
	}
	for worker := range r.workers[key] {
		state := worker.Stats().State()
		if state != session.StateIdle && state != session.StateDead {
			return errors.New("本轮结束后可切换角色")
		}
	}
	return r.opts.Cards.SetConversationRole(ctx, key, id, role)
}

func (r *Router) NewConversation(ctx context.Context, key, id, title string, role cards.AgentRole) (cards.Conversation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.opts.Cards.NewRoleConversation(ctx, key, id, title, role)
}

func (r *Router) sessionDirectoryMissing(id string) (bool, error) {
	root := r.opts.NekocodeSessionsDir
	if root == "" || session.CheckSnapshot("", id) == session.SnapshotInvalidID {
		return false, errors.New("无效的会话存储路径")
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return false, errors.New("会话存储暂时不可用")
	}
	info, err = os.Lstat(filepath.Join(root, id))
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, errors.New("会话路径不是目录")
	}
	return false, nil
}

// Caller holds mu. Only the currently bound session may be removed.
func (r *Router) deleteTarget(ctx context.Context, route string) (string, error) {
	if r.submissions[route] > 0 {
		return "", errors.New("当前正在提交消息，请稍后删除")
	}
	r.persistMu.Lock()
	m := r.readSessionMapLocked()
	r.persistMu.Unlock()
	if m == nil {
		return "", errors.New("会话映射无法读取")
	}
	target := m[route]
	for worker := range r.workers[route] {
		state := worker.Stats().State()
		if state != session.StateIdle && state != session.StateDead {
			return "", errors.New("请在当前轮次结束后删除")
		}
		if liveID := worker.CurrentSession(); liveID != "" && state != session.StateDead {
			if target != "" && target != liveID {
				return "", errors.New("会话正在切换，请刷新后重试")
			}
			target = liveID
		}
	}
	if target == "" {
		var err error
		target, err = r.store.LastCardSession(ctx, route)
		if err != nil {
			return "", err
		}
	}
	return target, r.checkSessionOwner(ctx, m, route, target)
}

func (r *Router) checkSessionOwner(ctx context.Context, bindings map[string]string, route, sid string) error {
	if sid == "" {
		return nil
	}
	for key, id := range bindings {
		if key != route && id == sid {
			return errors.New("会话仍与其他任务绑定")
		}
	}
	if r.store != nil {
		shared, err := r.store.OtherSessionOwner(ctx, route, sid)
		if err != nil {
			return err
		}
		if shared {
			return errors.New("会话仍与其他对话绑定")
		}
	}
	return nil
}

// BindWorkspace serializes the choice with worker startup across all conversations in a task.
func (r *Router) BindWorkspace(ctx context.Context, key, cardID, workspaceID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	reg := r.opts.Cards
	c, err := reg.Lookup(ctx, key)
	if err != nil || c.Key != key || c.ID != cardID {
		return cards.ErrWorkspaceBinding
	}
	w, err := reg.Workspace(ctx, workspaceID)
	if err != nil {
		return err
	}
	if err := w.CheckDirectory(); err != nil {
		return err
	}
	if err := r.checkWorkspaceBinding(c, w); err != nil {
		return err
	}
	return reg.BindWorkspace(ctx, key, cardID, workspaceID)
}

// Only registration of the existing execution directory is allowed.
func (r *Router) CanBindWorkspace(_ context.Context, c cards.Card, w cards.Workspace) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.checkWorkspaceBinding(c, w)
}

func (r *Router) checkWorkspaceBinding(c cards.Card, w cards.Workspace) error {
	if c.Deleting || r.deleting[c.Key] || c.Project != nil && c.Project.ID != w.ID {
		return cards.ErrWorkspaceBinding
	}
	if c.Project != nil {
		return nil
	}
	path, _, err := r.WorkspacePath(c)
	if err != nil {
		return err
	}
	// A registration for the current directory changes metadata only.
	current, resolveErr := filepath.EvalSymlinks(path)
	if resolveErr == nil && current == w.Path {
		return nil
	}
	return errors.Join(cards.ErrWorkspaceBinding, errors.New("任务创建后不能更换工作目录"))
}
