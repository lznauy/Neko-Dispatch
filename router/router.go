// Package router 将企业微信消息按会话目标（群 ChatID / 私聊 UserID）
// 路由到独立的 session，并负责会话生命周期与消息去重。
package router

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"wecom-bot/obs"
	"wecom-bot/session"
	"wecom-bot/wecom"
)

const (
	seenTTL = 10 * time.Minute
	seenMax = 4096
	// 恢复会话的子进程在启动后短时间内即异常退出，视为 resume 失败，
	// 清除映射以便下次新建会话。
	resumeFailWindow = 15 * time.Second
)

// Options 路由器配置。
type Options struct {
	Session session.Options
	// BotNames contains the exact display names and aliases stripped from group messages.
	BotNames []string
	// WorkDirBase 是每群独立工作目录的父目录；为空则全部共用进程 cwd。
	WorkDirBase string
	// SharedWorkDir 非空时，所有会话共用该已存在的工作区（优先于 WorkDirBase）。
	SharedWorkDir string
	// DataDir 存放 chatID → session_id 映射。为空则退回工作区目录，
	// 再退回进程当前目录（仅为兼容旧行为，生产入口总会设置它）。
	DataDir string
	// NekocodeSessionsDir 是 NekoCode 的会话根目录（<home>/.nekocode/sessions）。
	// 非空时，恢复前会校验会话快照仍然存在：NekoCode 会删除没有对话历史的
	// 空会话，而映射可能还指向它，直接 --resume 会让子进程启动失败并丢掉
	// 当前这条消息。为空表示无法校验，保持旧行为。
	NekocodeSessionsDir string
	// IdleTimeout 是会话空闲多久后回收子进程。零值表示用默认 10 分钟；
	// 负值表示不回收。回收只结束进程，session_id 映射保留，下条消息恢复会话。
	IdleTimeout time.Duration
	// IdleSweep 是空闲扫描间隔，默认 1 分钟。
	IdleSweep time.Duration
}

// Router 维护 chatID → *session.Session 映射。
type Router struct {
	opts   Options
	sender *wecom.Client

	mu        sync.Mutex
	sessions  map[string]*entry
	closed    bool
	processes sync.WaitGroup

	persistMu sync.Mutex
	seenMu    sync.Mutex
	seen      map[string]time.Time

	// obs 是观测事件汇点；Store 与 Live 可为空（只保留内存统计）。
	obsMu sync.Mutex
	store *obs.Store
	live  *obs.Live

	// idleStop 停止空闲回收循环；由 StartIdleReaper 创建。
	idleStop chan struct{}
	// now 可在测试中替换，便于推进时间而不真的等待。
	now func() time.Time
}

type entry struct {
	sess     *session.Session
	chatID   string
	lastUsed time.Time
}

// SetObservability routes observation events to the given store.
func (r *Router) SetObservability(store *obs.Store, live *obs.Live) {
	r.obsMu.Lock()
	r.store, r.live = store, live
	r.obsMu.Unlock()
}

// New 创建路由器。sender 用于向群聊投递会话输出。
func New(opts Options, sender *wecom.Client) *Router {
	names := make([]string, 0, len(opts.BotNames))
	for _, name := range opts.BotNames {
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	opts.BotNames = names
	return &Router{
		opts: opts, sender: sender,
		sessions: make(map[string]*entry), seen: make(map[string]time.Time),
		now: time.Now,
	}
}

// emit records one lifecycle event. The dashboard reads the persisted log
// through Store.Events, so there is no second in-memory copy to keep in sync.
func (r *Router) emit(kind, chatID, detail string) {
	r.obsMu.Lock()
	store := r.store
	r.obsMu.Unlock()
	if store != nil {
		store.EnqueueEvent(kind, chatID, detail)
	}
}

// Dispatch 处理一条入站消息。
func (r *Router) Dispatch(ctx context.Context, sender *wecom.Client, reqID string, msg wecom.Message) {
	if msg.EventType != "" {
		// 进群/退群等事件：目前仅记录日志，session 仍按消息驱动创建。
		log.Printf("[router] event: %s raw=%s", msg.EventType, msg.Raw)
		return
	}
	if msg.ID != "" && !r.accept(msg.BotID+"\x00"+msg.ID) {
		return // 重复投递，静默丢弃
	}
	chatID := msg.ChatTarget()
	if chatID == "" {
		return
	}
	msg = normalizeMessage(msg, r.opts.BotNames...)
	// Commands use the current instruction only, even when quoting images.
	if arg, ok := parseFileCommand(msg.Text); ok {
		r.sendFile(ctx, sender, reqID, chatID, arg)
		return
	}
	text := messageText(msg)
	if text == "" && len(msg.Images) == 0 {
		return
	}
	preview := truncateLog(text)
	log.Printf("[router] message: chat=%s from=%s text=%q images=%d", chatID, msg.FromUserID, preview, len(msg.Images))
	sess, err := r.sessionFor(ctx, chatID)
	if err != nil {
		log.Printf("[router] session for %s: %v", chatID, err)
		_ = sender.ReplyText(ctx, reqID, "会话创建失败: "+err.Error())
		return
	}
	paths, err := r.saveImages(ctx, chatID, msg.ID, msg.Images)
	if err != nil {
		log.Printf("[router] download images for %s: %v", chatID, err)
		_ = sender.ReplyText(ctx, reqID, "图片下载失败，请重发。")
		return
	}
	if err := sess.SendImage(msg.ID, text, paths); err != nil {
		log.Printf("[router] send to session %s: %v", chatID, err)
		_ = sender.SendMarkdown(ctx, chatID, "会话已断开，请重新发送消息。")
		r.dropSession(chatID, sess)
	}
}

// normalizeMessage prepares text and attachments once for routing and delivery.
// Quoted context stays separate so it cannot become command arguments.
func normalizeMessage(msg wecom.Message, names ...string) wecom.Message {
	if msg.IsGroup() {
		msg.Text = stripGroupMentions(msg.Text, names...)
		msg.QuotedText = stripGroupMentions(msg.QuotedText, names...)
	}
	msg.Images = msg.ImageAttachments()
	return msg
}

// messageText combines normalized text with quoted background for the model.
func messageText(msg wecom.Message) string {
	text := msg.Text
	quote := msg.QuotedText
	if quote != "" {
		if text != "" {
			text += "\n\n"
		}
		text += "[引用消息，仅作背景]\n" + quote
	}
	return text
}

// sessionFor 返回 chatID 对应的会话，不存在或已退出则创建。
func (r *Router) sessionFor(ctx context.Context, chatID string) (*session.Session, error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, errors.New("router closed")
	}
	if e, ok := r.sessions[chatID]; ok && e.sess.Stats().State() != session.StateDead {
		e.lastUsed = time.Now()
		r.mu.Unlock()
		return e.sess, nil
	}
	// A dead slot is kept in the router map only until the next message
	// replaces it; obs.Live already dropped it when the process exited.
	var stale *entry
	if e, ok := r.sessions[chatID]; ok {
		stale = e
	}
	opts := r.opts.Session
	if r.opts.SharedWorkDir != "" {
		opts.Dir = r.opts.SharedWorkDir
	} else {
		opts.Dir = r.workDir(chatID)
	}
	// 尝试恢复上次（或上次进程生命周期内）的会话。映射可能指向一个已被
	// NekoCode 删除的空会话；先校验，避免带着必然失败的 --resume 启动进程。
	opts.ResumeSessionID = r.loadSessionID(chatID)
	if opts.ResumeSessionID != "" && !r.resumeTargetExists(opts.ResumeSessionID) {
		log.Printf("[router] session %s no longer exists on disk, starting a new session", opts.ResumeSessionID)
		r.saveSessionID(chatID, "")
		opts.ResumeSessionID = ""
	}
	resumed := opts.ResumeSessionID
	startedAt := time.Now()
	opts.OnSession = func(id string) {
		r.saveSessionID(chatID, id)
	}
	opts.OnExit = func(err error) {
		if resumed != "" && err != nil && time.Since(startedAt) < resumeFailWindow {
			// 恢复失败，清除映射回退到新建会话。
			log.Printf("[router] resume %s failed, falling back to new session: %v", resumed, err)
			r.emit("session_resume_failed", chatID, err.Error())
			r.saveSessionID(chatID, "")
		}
		log.Printf("[router] session %s exited: %v", chatID, err)
	}
	// The observer must be created together with the session so it always
	// receives the session's own Stats; assigning opts.Observer after New
	// would be ignored because New copies its options.
	sess := session.New(opts, func(stats *session.Stats) session.Observer {
		return r.newObserver(chatID, r.live, stats)
	})
	if err := sess.Start(ctx, r.frameHandler(chatID)); err != nil {
		r.live.ForgetSession(chatID, sess.Stats())
		sess.Close()
		r.mu.Unlock()
		// A process that never came up leaves no trace in the event log
		// otherwise; the caller gets the error, but a restart later cannot
		// tell why the chat was failing.
		r.emit("session_start_failed", chatID, err.Error())
		return nil, err
	}
	r.processes.Add(1)
	go func() {
		defer r.processes.Done()
		sess.Wait()
	}()
	r.sessions[chatID] = &entry{sess: sess, chatID: chatID, lastUsed: time.Now()}
	log.Printf("[router] session created: %s (total %d)", chatID, len(r.sessions))
	r.mu.Unlock()
	if stale != nil {
		// The replaced process already exited; Close is idempotent and
		// releases its pipes and observation poller.
		stale.sess.Close()
	}
	return sess, nil
}

// frameHandler 把会话输出回发到对应群聊。
func (r *Router) frameHandler(chatID string) session.Handler {
	return func(final bool, text string) {
		if !final || text == "" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := r.sender.SendMarkdown(ctx, chatID, text); err != nil {
			log.Printf("[router] deliver to %s: %v", chatID, err)
		} else {
			log.Printf("[router] delivered result to %s (%d bytes)", chatID, len(text))
		}
	}
}

// truncateLog 返回按 rune 截断到 50 字符的日志预览，避免切在 UTF-8
// 多字节序列中间产生乱码。
func truncateLog(text string) string {
	runes := []rune(text)
	if len(runes) > 50 {
		return string(runes[:50]) + "…"
	}
	return text
}

// drop 删除并关闭会话。
func (r *Router) drop(chatID string) {
	if e, ok := r.take(chatID); ok {
		e.sess.Close()
	}
}

// dropSession closes only the process whose send failed. Another request may
// already have replaced the routing slot while the failure notice was sent.
func (r *Router) dropSession(chatID string, failed *session.Session) {
	r.mu.Lock()
	e, ok := r.sessions[chatID]
	if ok && e.sess == failed {
		delete(r.sessions, chatID)
	}
	r.mu.Unlock()
	if ok && e.sess == failed {
		e.sess.Close()
	}
}

// take removes the chat from the routing table and returns its entry. The
// session id mapping on disk is left alone: it is what lets the next message
// resume the same conversation in a fresh subprocess.
func (r *Router) take(chatID string) (*entry, bool) {
	r.mu.Lock()
	e, ok := r.sessions[chatID]
	delete(r.sessions, chatID)
	r.mu.Unlock()
	return e, ok
}

// Count 返回活跃会话数。
func (r *Router) Count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sessions)
}

// Close 关闭所有会话。
func (r *Router) Close() {
	r.mu.Lock()
	r.closed = true
	if r.idleStop != nil {
		close(r.idleStop)
		r.idleStop = nil
	}
	entries := make([]*entry, 0, len(r.sessions))
	for _, e := range r.sessions {
		entries = append(entries, e)
	}
	r.sessions = make(map[string]*entry)
	r.mu.Unlock()
	for _, e := range entries {
		e.sess.Close()
	}
	// Include processes already removed by an idle sweep or a failed send:
	// their exit callbacks may still be finishing outside the routing lock.
	r.processes.Wait()
}

// accept 抑制回调重投递（msgid 去重，带 TTL 与容量上限）。
func (r *Router) accept(messageID string) bool {
	now := time.Now()
	r.seenMu.Lock()
	defer r.seenMu.Unlock()
	cutoff := now.Add(-seenTTL)
	for id, seenAt := range r.seen {
		if seenAt.Before(cutoff) {
			delete(r.seen, id)
		}
	}
	if _, exists := r.seen[messageID]; exists {
		return false
	}
	if len(r.seen) >= seenMax {
		var oldestID string
		var oldest time.Time
		for id, seenAt := range r.seen {
			if oldestID == "" || seenAt.Before(oldest) {
				oldestID, oldest = id, seenAt
			}
		}
		delete(r.seen, oldestID)
	}
	r.seen[messageID] = now
	return true
}
