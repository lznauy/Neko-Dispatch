// Package router 将企业微信消息按会话目标（群 ChatID / 私聊 UserID）
// 路由到独立的 session，并负责会话生命周期与消息去重。
package router

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"nekodispatch/cards"
	"nekodispatch/obs"
	"nekodispatch/session"
	"nekodispatch/wecom"
)

const (
	seenTTL = 10 * time.Minute
	seenMax = 4096
)

// Options 路由器配置。
type ExternalPolicy struct {
	Workspace    string
	ApproveTools []string
}

type Options struct {
	ExternalPolicies map[string]ExternalPolicy
	Channels         map[string]*wecom.Client
	Cards            *cards.Registry
	Session          session.Options
	// BotNames contains the exact display names and aliases stripped from group messages.
	BotNames []string
	// WorkDirBase 是每群独立工作目录的父目录；未设置时使用数据目录下的 workspaces。
	WorkDirBase string
	// SharedWorkDir 非空时，所有会话共用该已存在的工作区（优先于 WorkDirBase）。
	SharedWorkDir string
	// DataDir 存放 chatID → session_id 映射。为空则退回工作区目录，
	// 再退回进程当前目录（仅为兼容旧行为，生产入口总会设置它）。
	DataDir string
	// NekocodeSessionsDir is used for live file observation and verifying deletions.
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

	mu          sync.Mutex
	sessions    map[string]*entry
	closed      bool
	processes   sync.WaitGroup
	workers     map[string]map[*session.Session]chan struct{}
	deleting    map[string]bool
	submissions map[string]int

	catalogMu sync.Mutex
	catalog   session.ModelCatalog
	catalogAt time.Time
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
	policy   cards.RolePolicy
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
		submissions: make(map[string]int), workers: make(map[string]map[*session.Session]chan struct{}), deleting: make(map[string]bool),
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

// RegisterWeCom makes a newly configured bot available to inbound and resumed tasks.
func (r *Router) RegisterWeCom(id string, client *wecom.Client) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.opts.Channels[id] = client
}

func (r *Router) RegisterExternalPolicy(id string, policy ExternalPolicy) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.opts.ExternalPolicies == nil {
		r.opts.ExternalPolicies = map[string]ExternalPolicy{}
	}
	r.opts.ExternalPolicies[id] = policy
}

// Dispatch 处理一条入站消息。
func (r *Router) Dispatch(ctx context.Context, sender *wecom.Client, reqID string, msg wecom.Message) {
	r.dispatch(ctx, ctx, sender, reqID, msg, msg.BotID, msg.ChatTarget(), r.opts.BotNames, "", "")
}

// DispatchWeCom uses the identity of the authenticated connection even when the
// platform omits aibotid in a callback.
func (r *Router) DispatchWeCom(ctx context.Context, botID string, names []string, reqID string, msg wecom.Message) {
	r.DispatchWeComWithTemplate(ctx, botID, names, reqID, msg, "")
}

func (r *Router) DispatchWeComWithTemplate(ctx context.Context, botID string, names []string, reqID string, msg wecom.Message, template string) {
	r.DispatchWeComInWorkspace(ctx, botID, names, reqID, msg, template, "")
}

func (r *Router) DispatchWeComInWorkspace(ctx context.Context, botID string, names []string, reqID string, msg wecom.Message, template, workspaceID string) {
	r.DispatchWeComCallback(ctx, ctx, botID, names, reqID, msg, template, workspaceID)
}

// DispatchWeComCallback ties incoming transfers to the channel while keeping
// the headless session alive across credential rotation and channel edits.
func (r *Router) DispatchWeComCallback(lifetime, channel context.Context, botID string, names []string, reqID string, msg wecom.Message, template, workspaceID string) {
	r.mu.Lock()
	sender := r.opts.Channels[botID]
	r.mu.Unlock()
	if sender == nil || (msg.BotID != "" && msg.BotID != botID) {
		return
	}
	key := r.opts.Cards.WeComKey(botID, msg.ChatTarget())
	if msg.ID != "" && key != msg.ChatTarget() {
		// Input UUIDs and image filenames can also be visible across shared workspaces.
		msg.ID = uuid.NewSHA1(uuid.NameSpaceOID, []byte(botID+"\x00"+msg.ID)).String()
	}
	r.dispatch(lifetime, channel, sender, reqID, msg, botID, key, names, template, workspaceID)
}

func (r *Router) dispatch(lifetime, ctx context.Context, sender *wecom.Client, reqID string, msg wecom.Message, botID, chatID string, names []string, template, workspaceID string) {
	if msg.EventType != "" {
		// 进入单聊、卡片操作等事件仅记录日志，任务由消息驱动。
		log.Printf("[router] event: %s raw=%s", msg.EventType, msg.Raw)
		return
	}
	if msg.ID != "" && !r.accept(botID+"\x00"+msg.ID) {
		return // 重复投递，静默丢弃
	}
	target := msg.ChatTarget()
	if target == "" {
		return
	}
	msg = normalizeMessage(msg, names...)
	// Commands use the current instruction only, even when quoting images.
	if arg, ok := parseFileCommand(msg.Text); ok {
		r.sendFile(ctx, sender, reqID, chatID, target, arg, workspaceID)
		return
	}
	// Headless counts both current and quoted image blocks in its per-turn limit.
	if len(msg.Images) > 8 {
		_ = sender.ReplyText(ctx, reqID, "一条消息最多支持 8 张图片（含引用），请分批发送。")
		return
	}
	text := messageText(msg)
	if text == "" && len(msg.Images) == 0 {
		return
	}
	preview := truncateLog(text)
	log.Printf("[router] message: chat=%s from=%s text=%q images=%d", chatID, msg.FromUserID, preview, len(msg.Images))
	chatType := msg.ChatType
	if chatType == "group" && !msg.IsGroup() {
		chatType = ""
	}
	var policy cards.RolePolicy
	if template != "" {
		instruction, p, err := r.opts.Cards.ChatTemplate(ctx, template)
		if err != nil {
			log.Printf("[router] load chat template %s: %v", template, err)
			_ = sender.ReplyText(ctx, reqID, "无法读取此连接绑定的任务模板，请联系管理员")
			return
		}
		text = instruction + "\n\n用户消息：\n" + text
		policy = p
	}
	_, err := r.Submit(lifetime, ctx, Submission{WorkspaceID: workspaceID, Policy: policy, Source: cards.WeCom, ChatType: chatType, Key: chatID, InputID: msg.ID, Text: text, PrepareImages: func() ([]string, error) {
		return r.saveImages(ctx, chatID, msg.ID, msg.Images)
	}})
	if err != nil && ctx.Err() == nil {
		log.Printf("[router] message for %s: %v", chatID, err)
		_ = sender.ReplyText(ctx, reqID, "会话暂时无法接收消息："+err.Error())
	}
}

// Ask sends dashboard input to the same FIFO and workspace as WeCom. The
// process belongs to the daemon even if the browser leaves during the turn.
func (r *Router) Ask(lifetime, request context.Context, chatID, text string) (session.TurnRecord, error) {
	return r.AskCard(lifetime, request, chatID, "", text)
}

func (r *Router) AskCard(lifetime, request context.Context, chatID, cardID, text string) (session.TurnRecord, error) {
	return r.Submit(lifetime, request, Submission{Source: cards.Dashboard, Key: chatID, CardID: cardID, Text: text})
}

// Submission identifies the origin of this input independently of the card's
// creator. IM submissions deliver asynchronously; callers of other origins
// receive only the correlated foreground result.
type Submission struct {
	WorkspaceID                        string // Source default used only when an inbound message creates a card.
	Policy                             cards.RolePolicy
	Source, Key, CardID, InputID, Text string
	ChatType                           string // WeCom callback metadata.
	Attachments                        []session.Attachment
	Preview                            session.PreviewHandler
	PrepareImages                      func() ([]string, error)
}

func (r *Router) Submit(lifetime, request context.Context, in Submission) (session.TurnRecord, error) {
	empty := session.TurnRecord{}
	if err := request.Err(); err != nil {
		return empty, err
	}
	release := r.reserveInput(in.Key)
	defer release()
	im := in.Source == cards.WeCom
	if in.Source == cards.Dashboard && in.InputID == "" && in.CardID != "" && r.opts.Cards != nil {
		role, err := r.opts.Cards.ManualConversationRole(request, in.Key, in.CardID)
		if err != nil {
			return empty, err
		}
		if role.ID != "" {
			in.Policy = role.RolePolicy
			if role.Instruction != "" {
				in.Text = "角色：" + role.Name + "\n" + role.Instruction + "\n\n用户消息：\n" + in.Text
			}
		}
	}
	sess, err := r.sessionWithPolicy(lifetime, in.Key, in.CardID, im, in.ChatType, in.Policy, in.WorkspaceID, in.InputID)
	if err != nil {
		return empty, err
	}
	var rec session.TurnRecord
	if im {
		var paths []string
		if in.PrepareImages != nil {
			paths, err = in.PrepareImages()
			if err != nil {
				return empty, fmt.Errorf("下载图片失败: %w", err)
			}
		}
		if err := request.Err(); err != nil {
			return empty, err
		}
		err = sess.SendImage(in.InputID, in.Text, paths)
	} else {
		rec, err = sess.AskWithAttachments(request, in.InputID, in.Text, in.Attachments, in.Preview)
		if len(rec.Attachments) > 0 {
			r.obsMu.Lock()
			store := r.store
			r.obsMu.Unlock()
			if store == nil {
				rec.Attachments = nil
			} else if publishErr := store.PublishTurnFiles(lifetime, in.Key, rec); publishErr != nil {
				log.Printf("[router] attachment links for %s: %v", in.Key, publishErr)
				rec.Attachments = nil
			}
		}
	}
	if err != nil && (im || sess.Stats().State() == session.StateDead) {
		r.dropSession(in.Key, sess)
	}
	return rec, err
}

// A card must remain routable between resolving its session and writing the
// user frame, including time spent fetching attachments.
func (r *Router) reserveInput(key string) func() {
	r.mu.Lock()
	r.submissions[key]++
	r.mu.Unlock()
	return func() { r.releaseInput(key) }
}

func (r *Router) releaseInput(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.submissions[key]--
	if r.submissions[key] == 0 {
		delete(r.submissions, key)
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
	return r.openSession(ctx, chatID, "", true, "")
}

func (r *Router) openSession(ctx context.Context, chatID, expectedID string, inbound bool, chatType string) (*session.Session, error) {
	return r.sessionWithPolicy(ctx, chatID, expectedID, inbound, chatType, cards.RolePolicy{}, "", "")
}

func (r *Router) sessionWithPolicy(ctx context.Context, chatID, expectedID string, inbound bool, chatType string, policy cards.RolePolicy, workspaceID, inputID string) (*session.Session, error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, errors.New("router closed")
	}
	card := cards.Card{Source: cards.WeCom, Key: chatID}
	sender, target := r.sender, chatID
	if registry := r.opts.Cards; registry != nil {
		var err error
		if inbound && expectedID == "" {
			card, err = registry.EnsureGroupInWorkspace(ctx, chatID, workspaceID)
		} else {
			card, err = registry.Lookup(ctx, chatID)
		}
		if err != nil || card.Deleting || (inbound && card.Source != cards.WeCom) || (expectedID != "" && card.ID != expectedID) {
			r.mu.Unlock()
			if err != nil {
				return nil, err
			}
			return nil, errors.New("任务已变更或正在删除，请刷新")
		}
		if inbound && chatType != "" {
			if err := registry.ObserveChatType(ctx, card, chatType); err != nil {
				r.mu.Unlock()
				return nil, err
			}
		}
		if card.Source == cards.Dashboard {
			available, checkErr := registry.ConversationAvailable(ctx, chatID, card.ID)
			if checkErr != nil || !available {
				r.mu.Unlock()
				if checkErr != nil {
					return nil, checkErr
				}
				return nil, errors.New("对话已删除或正在删除，请刷新")
			}
		}
		if !inbound && inputID == "" && policy == (cards.RolePolicy{}) {
			policy, err = registry.ConversationRolePackage(ctx, chatID, card.ID)
			if err != nil {
				r.mu.Unlock()
				return nil, err
			}
		}
		if !inbound && chatID != card.Key {
			handoff, err := registry.HandoffConversation(ctx, chatID, card.ID)
			if err != nil {
				r.mu.Unlock()
				return nil, err
			}
			if handoff.ExecutionID != "" {
				if handoff.Waiting() && handoff.ExecutionID != inputID {
					r.mu.Unlock()
					return nil, errors.New("交接执行结束后可继续对话")
				}
				policy = handoff.RolePolicy
			}
		}
		if r.opts.Channels != nil {
			sender, target = r.opts.Channels[card.BotID], card.Target
		}
		expectedID = card.ID
	}
	if e := r.sessions[chatID]; e != nil {
		state, id, established := e.sess.Stats().RoutingState()
		var disk session.SnapshotFileState
		if state != session.StateDead && established {
			disk = session.CheckSnapshot(r.opts.NekocodeSessionsDir, id)
		}
		if e.policy != policy && state != session.StateDead {
			if state != session.StateIdle || r.submissions[chatID] > 1 {
				r.mu.Unlock()
				return nil, errors.New("当前对话正在使用另一套执行配置，请在运行结束后重试")
			}
			delete(r.sessions, chatID)
			e.sess.Close()
		} else {
			switch disk {
			case session.SnapshotUnavailable:
				r.mu.Unlock()
				return nil, errors.New("会话存储暂时不可用，请稍后重试")
			case session.SnapshotInvalidID:
				r.mu.Unlock()
				return nil, errors.New("会话绑定无效，请检查映射")
			case session.SnapshotMissing:
				if state != session.StateIdle {
					r.mu.Unlock()
					return nil, errors.New("原会话快照已缺失，请在当前轮次结束后重新发送")
				}
				delete(r.sessions, chatID)
				e.sess.Close()
			default:
				if state != session.StateDead {
					e.lastUsed = time.Now()
					r.mu.Unlock()
					return e.sess, nil
				}
			}
		}
	}
	// A reaped or detached worker may still be writing its last turn. Wait
	// outside the routing lock before starting its successor.
	if current := r.sessions[chatID]; current == nil || current.sess.Stats().State() == session.StateDead {
		for worker, stopped := range r.workers[chatID] {
			r.mu.Unlock()
			// A failed stdin write marks a worker dead before its subprocess
			// necessarily exits. Finish its shutdown and observation callbacks.
			if current != nil && current.sess == worker && worker.PID() != 0 {
				worker.Close()
			}
			select {
			case <-stopped:
				return r.sessionWithPolicy(ctx, chatID, expectedID, inbound, chatType, policy, workspaceID, inputID)
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	// A dead slot is kept in the router map only until the next message
	// replaces it; obs.Live already dropped it when the process exited.
	var stale *entry
	if e, ok := r.sessions[chatID]; ok {
		stale = e
	}
	opts := r.opts.Session
	if card.Source == cards.External {
		policy, ok := r.opts.ExternalPolicies[card.Instance]
		if !ok || card.Workspace != policy.Workspace {
			r.mu.Unlock()
			return nil, errors.New("工单来源未启用或已变更原工作区")
		}
		opts.ToolApprovals = make(map[string]bool, len(policy.ApproveTools))
		for _, tool := range policy.ApproveTools {
			opts.ToolApprovals[tool] = true
		}
	}
	dir, err := r.cardDir(card)
	if err != nil {
		r.mu.Unlock()
		return nil, fmt.Errorf("工作目录不可用: %w", err)
	}
	opts.Dir = dir
	attachDir, err := r.attachmentDir(chatID)
	if err != nil {
		r.mu.Unlock()
		return nil, fmt.Errorf("附件目录不可用: %w", err)
	}
	opts.AttachmentDir = attachDir
	// The peer decides whether the requested session can be recovered.
	bindings, err := r.SessionBindings()
	resumed := bindings[chatID]
	if err == nil && resumed == "" && r.opts.Cards != nil && r.store != nil {
		resumed, err = r.store.LastCardSession(ctx, chatID)
	}
	if err == nil {
		err = r.checkSessionOwner(ctx, bindings, chatID, resumed)
	}
	if err != nil {
		r.mu.Unlock()
		return nil, err
	}
	if registry := r.opts.Cards; registry != nil {
		pref, err := registry.ConversationModelPreference(ctx, chatID, expectedID)
		if err != nil {
			r.mu.Unlock()
			return nil, err
		}
		opts.ModelPreference = pref.Model
		opts.ReasoningEffortPreference = pref.ReasoningEffort
	}
	if policy.Model != "" {
		opts.ModelPreference = policy.Model
		// Source-driven runs (WeCom template, schedule, webhook, handoff) that
		// override the model must not inherit an unrelated manual effort setting.
		if inbound || inputID != "" {
			opts.ReasoningEffortPreference = ""
		}
	}
	if reg := r.opts.Cards; reg != nil && (inbound || inputID != "") {
		if err := reg.SetConversationRolePackage(ctx, chatID, expectedID, policy); err != nil {
			r.mu.Unlock()
			return nil, err
		}
	}
	opts.Role = policy.Package
	opts.ToolApprovals = policy.LimitApprovals(opts.ToolApprovals)
	opts.ResumeSessionID = resumed
	opts.NewIfMissing = resumed != ""
	opts.PinSession = true
	var sess *session.Session
	opts.OnSession = func(id string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if current := r.sessions[chatID]; current != nil && current.sess == sess {
			r.saveSessionID(chatID, id)
			if resumed != "" && id != resumed {
				r.emit("session_detached", chatID, "session_not_found")
			}
		}
	}
	opts.OnExit = func(err error) {
		if errors.Is(err, session.ErrResumeFailed) {
			r.emit("session_resume_failed", chatID, err.Error())
		}
		log.Printf("[router] session %s exited: %v", chatID, err)
	}
	// The observer must be created together with the session so it always
	// receives the session's own Stats; assigning opts.Observer after New
	// would be ignored because New copies its options.
	sess = session.New(opts, func(stats *session.Stats) session.Observer {
		return r.newObserver(chatID, r.live, stats)
	})
	var deliver session.Handler
	if card.Source == cards.WeCom && sender != nil {
		deliver = frameHandler(sender, target)
	}
	if err := sess.Start(ctx, deliver); err != nil {
		r.live.ForgetSession(chatID, sess.Stats())
		sess.Close()
		r.mu.Unlock()
		// A process that never came up leaves no trace in the event log
		// otherwise; the caller gets the error, but a restart later cannot
		// tell why the chat was failing.
		r.emit("session_start_failed", chatID, err.Error())
		return nil, err
	}
	if r.workers[chatID] == nil {
		r.workers[chatID] = make(map[*session.Session]chan struct{})
	}
	stopped := make(chan struct{})
	r.workers[chatID][sess] = stopped
	r.processes.Add(1)
	go func() {
		defer r.processes.Done()
		sess.Wait()
		r.mu.Lock()
		delete(r.workers[chatID], sess)
		close(stopped)
		if len(r.workers[chatID]) == 0 {
			delete(r.workers, chatID)
		}
		r.mu.Unlock()
	}()
	r.sessions[chatID] = &entry{sess: sess, policy: policy, chatID: chatID, lastUsed: time.Now()}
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
func frameHandler(sender *wecom.Client, chatID string) session.Handler {
	return func(final bool, text string) {
		if !final || text == "" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := sender.SendMarkdown(ctx, chatID, text); err != nil {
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

// Interrupt never creates or resumes a process.
func (r *Router) Interrupt(ctx context.Context, key, userID, runID string) error {
	r.mu.Lock()
	e := r.sessions[key]
	r.mu.Unlock()
	if e == nil {
		return errors.New("当前轮次已变更或无法停止")
	}
	return e.sess.Interrupt(ctx, userID, runID)
}
