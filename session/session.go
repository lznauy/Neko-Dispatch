// Package session 管理一个群聊对应的独立会话：一个 nekocode --headless 子进程，
// 通过 NDJSON over stdio 双向通信（协议见 NekoCode docs/STREAM_JSON.md）。
package session

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	uuidgen "github.com/google/uuid"
)

// Handler 接收子进程产出的文本输出。
// final 为 true 时表示一个 turn 的最终 result；false 时为 assistant 中间文本。
type Handler func(final bool, text string)

// ErrResumeFailed means the headless server reported a fatal error before
// binding the requested session. A transport or process exit alone is ambiguous.
var ErrResumeFailed = errors.New("NekoCode 恢复会话失败")

// Observer receives persistence events. Callbacks can run concurrently from
// startup, the read loop and settlement timers; implementations must not block.
type Observer interface {
	SessionStarted(pid int, resumed bool)
	SessionID(id string, init map[string]any)
	TurnFinished(rec TurnRecord)
	SessionExited(err error, expected bool)
}

// Options 控制子进程行为。
type Options struct {
	Role            string // qualified NekoCode role package selected for this worker
	ModelPreference string // applied before this worker accepts its first user frame
	// Bin 是 nekocode CLI 可执行文件路径（如 nekocode-tui）。
	Bin string
	// Dir 是子进程工作目录（每个会话可独立，实现状态隔离）。
	Dir string
	// ResumeSessionID 非空时以 --resume 恢复已有会话。
	ResumeSessionID string
	NewIfMissing    bool // Accept a fresh binding only when NekoCode confirms the requested ID is missing.
	// PinSession rejects a peer that silently switches an established route to another session.
	PinSession bool
	// ToolApprovals limits host approval responses when set, including an empty allowlist.
	ToolApprovals map[string]bool
	// OnSession 在获知当前 session_id（含恢复后、会话切换）时回调。
	OnSession func(id string)
	// OnExit 在子进程意外退出时回调（ctx 取消导致的正常退出不回调）。
	OnExit func(err error)
	// Observer 接收持久化事件；为空时仍维护内存 Stats。
	Observer Observer
	// Stderr 接收子进程 stderr；为空时继承进程 stderr。
	Stderr io.Writer
}

// Session 是一个子进程会话。并发安全。
type Session struct {
	opts  Options
	stats *Stats

	cmd    *exec.Cmd
	stdin  io.WriteCloser
	cancel context.CancelFunc

	controlMu      sync.Mutex
	controlReplies map[string]chan controlResponse
	resumeReady    chan struct{} // closed by the reader before any resumed input can be sent
	resumeErr      error
	restoreModel   string // guarded by sendMu
	writeMu        sync.Mutex
	seenMu         sync.Mutex
	seen           map[string]bool // user message uuid 去重
	pid            int
	sessionMu      sync.Mutex
	sessionID      string // 当前会话 ID，从子进程帧中提取

	// sendMu keeps input registration in the same order as user frames on stdin.
	sendMu  sync.Mutex
	replyMu sync.Mutex
	replies map[string]*replyDestination

	// 观测侧：空闲时定期拉取 context.snapshot；只记录请求，响应在读到
	// control_response 时按 id 归并。run 结算请求复用同一通道。
	ctxMu      sync.Mutex
	ctxPollIDs map[string]struct{}
	ctxPoll    *time.Ticker
	ctxDone    chan struct{}
	ctxOnce    sync.Once
	done       chan struct{}
	settleWG   sync.WaitGroup

	// obsMu protects outstanding observation requests by their host-issued ID.
	obsMu        sync.Mutex
	runByRequest map[string]*pendingRun

	closed bool
}

// New 创建但并不启动会话。observerFor 在 Stats 创建之后调用，因此观察者
// 总能拿到与 Session 相同的 Stats；返回 nil 表示不观察。
func New(opts Options, observerFor func(*Stats) Observer) *Session {
	opts.Bin = executable(opts.Bin)
	s := &Session{
		controlReplies: make(map[string]chan controlResponse), restoreModel: opts.ModelPreference,
		seen: make(map[string]bool), stats: NewStats(),
		ctxPollIDs: make(map[string]struct{}), ctxDone: make(chan struct{}),
		runByRequest: make(map[string]*pendingRun),
	}
	if observerFor != nil {
		opts.Observer = observerFor(s.stats)
	}
	if opts.ResumeSessionID != "" {
		s.resumeReady = make(chan struct{})
	}
	s.opts = opts
	return s
}

// Stats 返回该会话的观测状态。
func (s *Session) Stats() *Stats {
	return s.stats
}

// Snapshot 返回 dashboard 消费的只读投影。
func (s *Session) Snapshot(chatID string) Snapshot { return s.Stats().Snapshot(chatID) }

// PID 返回当前子进程 pid（未启动或已退出时为 0）。
func (s *Session) PID() int {
	s.seenMu.Lock()
	defer s.seenMu.Unlock()
	return s.pid
}

// Start 启动子进程并开始读取输出。onFrame 回调在独立 goroutine 中执行。
func (s *Session) Start(ctx context.Context, onFrame Handler) error {
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel

	args := []string{"--headless"}
	if s.opts.Role != "" {
		args = append(args, "--role", s.opts.Role)
	}
	if s.opts.ResumeSessionID != "" {
		args = append(args, "--resume", s.opts.ResumeSessionID)
		if s.opts.NewIfMissing {
			args = append(args, "--new-if-missing")
		}
	}
	args = append(args, "--include-partial-messages")
	cmd := headlessCommand(runCtx, s.opts.Bin, s.opts.Dir, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return err
	}
	if s.opts.Stderr != nil {
		cmd.Stderr = s.opts.Stderr
	} else {
		cmd.Stderr = os.Stderr
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return fmt.Errorf("start %s: %w", s.opts.Bin, err)
	}
	s.cmd = cmd
	s.stdin = stdin
	s.done = make(chan struct{})
	s.setPID(cmd.Process.Pid)
	resumed := s.opts.ResumeSessionID != ""
	s.stats.Start(cmd.Process.Pid, resumed, 0)
	s.observer().SessionStarted(cmd.Process.Pid, resumed)
	s.startContextPolling()
	go func() {
		select {
		case <-runCtx.Done():
			// A descendant may inherit stdout after the main process is killed.
			// Closing our read end keeps shutdown from waiting on that child.
			_ = stdout.Close()
		case <-s.done:
		}
	}()

	go func() {
		defer close(s.done)
		readErr := s.readLoop(runCtx, stdout, onFrame)
		// EOF or a decode-stream failure means this protocol connection is
		// unusable. The process may still be waiting for stdin: cancel before
		// waiting so neither a broken stream nor an oversized frame leaks it.
		cancel()
		waitErr := cmd.Wait()
		expected := ctx.Err() != nil || s.isClosed()
		exitErr := firstErr(readErr, waitErr)
		if resumed && s.CurrentSession() == "" {
			s.finishResume(firstErr(exitErr, errors.New("NekoCode 在确认恢复前退出")))
		}
		s.setPID(0)
		if expected {
			s.stats.Died(nil)
		} else {
			s.stats.Died(exitErr)
		}
		s.stopObservations()
		// No more result frames can register settlements after readLoop ends.
		// Finish accepted turns before announcing exit or closing the store.
		s.settleWG.Wait()
		s.observer().SessionExited(exitErr, expected)
		if !expected && ctx.Err() == nil && !s.isClosed() && s.opts.OnExit != nil {
			s.opts.OnExit(exitErr)
		}
	}()
	return nil
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Session) observer() Observer {
	if s.opts.Observer == nil {
		return noopObserver{}
	}
	return s.opts.Observer
}

func (s *Session) setPID(pid int) {
	s.seenMu.Lock()
	s.pid = pid
	s.seenMu.Unlock()
}

func (s *Session) isClosed() bool {
	s.seenMu.Lock()
	defer s.seenMu.Unlock()
	return s.closed
}

// wireFrame is the union of the fields the host needs. Unknown fields are
// ignored, so newer NekoCode versions can add data without breaking hosts.
type wireFrame struct {
	Type              string          `json:"type"`
	Subtype           string          `json:"subtype"`
	RequestID         string          `json:"request_id"`
	SessionID         string          `json:"session_id"`
	UserMessageUUID   string          `json:"user_message_uuid"`
	RunID             string          `json:"run_id"`
	Model             string          `json:"model"`
	CWD               string          `json:"cwd"`
	Version           string          `json:"nekocode_version"`
	Event             json.RawMessage `json:"event"`
	MessageID         string          `json:"message_id"`
	SubagentID        string          `json:"nekocode_subagent_id"`
	ParentToolUseID   string          `json:"parent_tool_use_id"`
	EventType         string          `json:"event_type"`
	Payload           json.RawMessage `json:"payload"`
	Result            string          `json:"result"`
	IsError           bool            `json:"is_error"`
	ErrorCode         string          `json:"error_code"`
	ReplacedSessionID string          `json:"replaced_session_id"`
	Reason            string          `json:"reason"`
	Fatal             bool            `json:"fatal"`
	Error             string          `json:"error"`
	RejectedUUID      *string         `json:"rejected_uuid"`
	DurationMS        int64           `json:"duration_ms"`
	StopReason        string          `json:"stop_reason"`
	StepCount         int             `json:"step_count"`
	Usage             *Usage          `json:"nekocode_usage"`
	Errors            []string        `json:"errors"`
	Capabilities      []string        `json:"capabilities"`
	Source            struct {
		Kind string `json:"kind"`
	} `json:"nekocode_source"`
	Server struct {
		SessionID string `json:"session_id"`
		// model is a ModelSelection object in current protocol versions and a
		// bare string in older ones. Decoding it as a string made the whole
		// init frame fail, which silently dropped every capability.
		Model FlexibleString `json:"model"`
	} `json:"server"`
	Response struct {
		Subtype   string          `json:"subtype"`
		RequestID string          `json:"request_id"`
		Body      json.RawMessage `json:"response"`
		Error     string          `json:"error"`
	} `json:"response"`
	Message struct {
		ID      string `json:"id"`
		Content []struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			ToolUseID string          `json:"tool_use_id"`
			IsError   bool            `json:"is_error"`
			Input     json.RawMessage `json:"input"`
		} `json:"content"`
	} `json:"message"`
}

func (s *Session) readLoop(ctx context.Context, stdout io.Reader, onFrame Handler) error {
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024) // 协议单帧上限 8 MiB，留余量
	for sc.Scan() {
		if ctx.Err() != nil {
			return nil
		}
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		// A frame that fails to decode must not be dropped in silence: the
		// host would lose capability and lifecycle frames without a trace.
		var f wireFrame
		if err := json.Unmarshal(line, &f); err != nil {
			reportDecodeError(err)
			continue
		}
		id := f.boundSessionID()
		if s.opts.ResumeSessionID != "" && s.CurrentSession() == "" {
			if f.Type == "system" && f.Subtype == "error" && f.Fatal {
				return fmt.Errorf("%w [%s]: %s", ErrResumeFailed, f.ErrorCode, f.Error)
			}
			if f.Type != "system" || f.Subtype != "session_bound" || id == "" {
				return errors.New("NekoCode 未确认请求的会话绑定")
			}
			replaced := id != s.opts.ResumeSessionID
			if replaced && !(s.opts.NewIfMissing && f.ReplacedSessionID == s.opts.ResumeSessionID && f.Reason == "session_not_found") {
				return errors.New("NekoCode 返回的 session 与请求的恢复目标不一致")
			}
			s.setSessionID(id)
			s.stats.BoundSession(id, !replaced)
			s.observer().SessionID(id, nil)
			s.finishResume(nil)
			continue
		}
		if id != "" {
			if pinned := s.CurrentSession(); s.opts.PinSession && pinned != "" && id != pinned {
				return errors.New("NekoCode 返回的 session 与固定绑定不一致")
			}
			s.setSessionID(id)
		}
		s.observe(&f, line, onFrame)
	}
	return sc.Err()
}

// Only the reader completes a pending restore. Closing the channel publishes its error.
func (s *Session) finishResume(err error) {
	s.resumeErr = err
	close(s.resumeReady)
}

func (s *Session) awaitResume(ctx context.Context) error {
	if s.resumeReady == nil {
		return nil
	}
	select {
	case <-s.resumeReady:
		return s.resumeErr
	default:
	}
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case <-s.resumeReady:
		return s.resumeErr
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errors.New("等待 NekoCode 确认会话恢复超时")
	case <-s.ctxDone:
		select {
		case <-s.resumeReady:
			return s.resumeErr
		default:
			return errors.New("NekoCode 恢复连接已关闭")
		}
	}
}

func (f *wireFrame) boundSessionID() string {
	if f.SessionID != "" {
		return f.SessionID
	}
	return f.Server.SessionID
}

// observe converts one frame into stats/observer updates. The text handler
// contract stays identical: assistant text and the final result.
func (s *Session) observe(f *wireFrame, raw []byte, onFrame Handler) {
	obs := s.observer()
	switch f.Type {
	case "system":
		s.observeSystem(f, obs, onFrame)
	case "stream_event":
		var event struct {
			Type  string
			Delta struct{ Type, Text string }
		}
		if f.SubagentID == "" && f.ParentToolUseID == "" && json.Unmarshal(f.Event, &event) == nil && event.Type == "content_block_delta" && event.Delta.Type == "text_delta" {
			s.preview(f.UserMessageUUID, TextEdit{ID: f.MessageID, Text: event.Delta.Text})
		}
	case "assistant":
		mainMessage := f.SubagentID == "" && f.ParentToolUseID == ""
		showText := mainMessage
		for _, blk := range f.Message.Content {
			if blk.Type == "tool_use" {
				if mainMessage {
					s.preview(f.UserMessageUUID, TextEdit{Reset: true})
				}
				showText = false
				break
			}
		}
		for _, blk := range f.Message.Content {
			switch blk.Type {
			case "tool_use":
				detail := toolArgSummary(blk.Input)
				s.stats.ToolStarted(blk.ID, blk.Name, detail)
			case "text":
				if showText {
					s.preview(f.UserMessageUUID, TextEdit{ID: f.Message.ID, Text: blk.Text, Replace: true})
				}
				if strings.TrimSpace(blk.Text) != "" && onFrame != nil {
					onFrame(false, blk.Text)
				}
			}
		}
	case "user":
		for _, blk := range f.Message.Content {
			if blk.Type == "tool_result" {
				s.stats.ToolFinished(blk.ToolUseID, blk.IsError)
			}
		}
	case "result":
		rec := TurnRecord{
			ID: f.UserMessageUUID, UserUUID: f.UserMessageUUID, RunID: f.RunID,
			FinishedAt: time.Now(), DurationMS: f.DurationMS, StepCount: f.StepCount,
			StopReason: f.StopReason, IsError: f.IsError, ResultText: f.Result,
		}
		if f.Usage != nil {
			rec.Usage = *f.Usage
		}
		if len(f.Errors) > 0 {
			rec.Error = f.Errors[0]
		}
		// Settle through the runtime's observe.run projection when available;
		// the result frame supplies tokens and is the fallback after settleWait.
		rec = s.stats.Capture(rec)
		if rec.IsError && f.completedWithAnswer(rec.ToolErrors) {
			rec.IsError = false
		}
		s.beginRunObservation(rec, onFrame)
	case "control_request":
		s.answerControl(raw)
	case "control_response":
		s.observeControlResponse(f)
	}
}

// Tool failures may arrive via observe.run after chat delivery. An explicit
// success with a final answer can override an aggregate is_error immediately.
func (f *wireFrame) completedWithAnswer(toolErrors int) bool {
	if f.Fatal || f.Error != "" || f.ErrorCode != "" || len(f.Errors) != 0 || strings.TrimSpace(f.Result) == "" {
		return false
	}
	if f.Subtype != "" && f.Subtype != "success" {
		return false
	}
	switch f.StopReason {
	case "completed", "success":
		return true
	case "":
		// Legacy frames with no terminal status need evidence of a tool error.
		return f.Subtype == "success" || toolErrors > 0
	default:
		return false
	}
}

func (s *Session) observeSystem(f *wireFrame, obs Observer, onFrame Handler) {
	switch f.Subtype {
	case "init":
		model := firstNonEmpty(f.Model, f.Server.Model.String())
		init := map[string]any{
			"model": model, "cwd": f.CWD,
			"nekocode_version": f.Version, "capabilities": toAnySlice(f.Capabilities),
		}
		s.stats.SetSession(f.boundSessionID(), init)
		obs.SessionID(f.boundSessionID(), init)
		s.replyMu.Lock()
		dest := s.replies[f.UserMessageUUID]
		dashboard := dest != nil && dest.dashboard
		s.replyMu.Unlock()
		s.stats.startRun(f.RunID, model, "thinking", f.Source.Kind == "task_completion" && f.RunID != "", dashboard && s.stats.Capability("interrupt"))
	case "session_changed":
		s.stats.SetSession(f.SessionID, nil)
		obs.SessionID(f.SessionID, nil)
	case "nekocode_event":
		s.observeEvent(f, obs)
	case "error":
		if f.RejectedUUID != nil && s.stats.Reject(*f.RejectedUUID) {
			id := *f.RejectedUUID
			reply := s.takeReply(id)
			s.seenMu.Lock()
			delete(s.seen, id)
			s.seenMu.Unlock()
			deliverReply(onFrame, TurnRecord{UserUUID: id, IsError: true, ResultText: "输入被拒绝: " + firstNonEmpty(f.Error, "请稍后重试。")}, reply)
		}
		if f.Fatal {
			s.stats.Notice("error", "连接错误")
		}
	}
}

func (s *Session) observeEvent(f *wireFrame, obs Observer) {
	switch f.EventType {
	case "phase_changed":
		var p struct {
			Phase string `json:"phase"`
		}
		if json.Unmarshal(f.Payload, &p) == nil && p.Phase != "" {
			s.stats.Phase(p.Phase)
		}
	case "context_updated":
		var p struct {
			Context ContextSnapshot `json:"context"`
		}
		if json.Unmarshal(f.Payload, &p) == nil && p.Context.Budget > 0 {
			s.stats.ContextUpdated(p.Context)
		}
	case "subagent_started":
		var p struct {
			Profile string `json:"profile"`
			Type    string `json:"type"`
		}
		_ = json.Unmarshal(f.Payload, &p)
		profile := firstNonEmpty(p.Profile, p.Type)
		s.stats.Notice("subagent", profile)
	}
}

func toAnySlice(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func (s *Session) setSessionID(id string) {
	s.sessionMu.Lock()
	changed := s.sessionID != id
	s.sessionID = id
	s.sessionMu.Unlock()
	if changed && s.opts.OnSession != nil {
		s.opts.OnSession(id)
	}
}

// CurrentSession 返回当前已知的 session_id（尚未获知时为空）。
func (s *Session) CurrentSession() string {
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	return s.sessionID
}

// answerControl 自动应答服务端反向请求：审批按配置放行或拒绝，提问一律拒绝。
func (s *Session) answerControl(line []byte) {
	var f struct {
		RequestID string `json:"request_id"`
		Request   struct {
			Subtype string `json:"subtype"`
			Tool    string `json:"tool_name"`
		} `json:"request"`
	}
	if json.Unmarshal(line, &f) != nil || f.RequestID == "" {
		return
	}
	resp := map[string]any{
		"subtype":    "success",
		"request_id": f.RequestID,
	}
	switch f.Request.Subtype {
	case "can_use_tool":
		// 群聊机器人场景无人工审批环节，工具调用一律放行（仅当次请求，不落权限规则）。
		behavior := "allow"
		if s.opts.ToolApprovals != nil && !s.opts.ToolApprovals[f.Request.Tool] {
			behavior = "deny"
		}
		resp["response"] = map[string]any{"behavior": behavior}
	case "nekocode_question":
		resp["response"] = map[string]any{"rejected": true}
	default:
		return
	}
	s.send(map[string]any{"type": "control_response", "response": resp})
}

// Send 提交一轮用户输入。uuid 需在同一会话内唯一。
func (s *Session) Send(uuid, text string) error {
	return s.SendImage(uuid, text, nil)
}

// Ask registers a destination before writing so even an immediate result or
// queue rejection reaches the requesting browser. Disconnecting a browser
// stops its wait while the accepted turn retains its delivery destination.
func (s *Session) Ask(ctx context.Context, text string) (TurnRecord, error) {
	return s.AskWithID(ctx, "", text)
}

func (s *Session) AskWithID(ctx context.Context, id, text string) (TurnRecord, error) {
	return s.AskWithPreview(ctx, id, text, nil)
}

func (s *Session) AskWithPreview(ctx context.Context, id, text string, preview PreviewHandler) (TurnRecord, error) {
	return s.AskWithAttachments(ctx, id, text, nil, preview)
}

func (s *Session) AskWithAttachments(ctx context.Context, id, text string, files []Attachment, preview PreviewHandler) (TurnRecord, error) {
	if err := ctx.Err(); err != nil {
		return TurnRecord{}, err
	}
	if err := s.awaitResume(ctx); err != nil {
		return TurnRecord{}, err
	}
	dashboard := id == ""
	if dashboard {
		id = uuidgen.NewString()
	}
	dest := &replyDestination{dashboard: dashboard, result: make(chan TurnRecord, 1), streaming: preview != nil}
	reply := dest.result
	if err := s.submitQuestion(id, text, files, dest); err != nil {
		return TurnRecord{}, err
	}
	var tick <-chan time.Time
	if preview != nil {
		timer := time.NewTicker(40 * time.Millisecond)
		defer timer.Stop()
		tick = timer.C
		// Keep the final destination registered if the browser disconnects.
		defer func() { s.replyMu.Lock(); dest.stopPreview(); s.replyMu.Unlock() }()
	}
	for {
		select {
		case <-tick:
			s.replyMu.Lock()
			edits := dest.edits
			dest.edits = nil
			dest.bytes = 0
			s.replyMu.Unlock()
			if len(edits) > 0 {
				if err := preview(edits); err != nil {
					return TurnRecord{}, err
				}
			}

		case rec := <-reply:
			return rec, nil
		case <-ctx.Done():
			return TurnRecord{}, ctx.Err()
		case <-s.done:
			select {
			case rec := <-reply:
				return rec, nil
			default:
				return TurnRecord{}, errors.New("会话进程已经退出，请查看轮次记录")
			}
		}
	}
}

// Reserve the destination and submit its frame as one operation with respect to
// other sends. A replay must never take ownership of an existing turn.
func (s *Session) submitQuestion(id, text string, files []Attachment, dest *replyDestination) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	s.seenMu.Lock()
	seen := s.seen[id]
	s.seenMu.Unlock()
	s.replyMu.Lock()
	if seen || s.replies[id] != nil {
		s.replyMu.Unlock()
		return errors.New("该请求 ID 已提交")
	}
	if s.replies == nil {
		s.replies = make(map[string]*replyDestination)
	}
	s.replies[id] = dest
	s.replyMu.Unlock()
	if err := s.sendAttachmentsLocked(id, text, files); err != nil {
		s.replyMu.Lock()
		delete(s.replies, id)
		s.replyMu.Unlock()
		return err
	}
	return nil
}

// SendImage 提交一轮用户输入，可附带本地图片文件（相对子进程工作目录的
// 路径，由调用方保证文件已落盘）。图片以 image content block 传递，
// headless 端按 [Image #N] marker 约定挂进运行时附件信封。
func (s *Session) SendImage(uuid, text string, images []string) error {
	if err := s.awaitResume(context.Background()); err != nil {
		return err
	}
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	return s.sendImageLocked(uuid, text, images)
}

func (s *Session) sendImageLocked(uuid, text string, images []string) error {
	// 空 uuid 无法区分轮次，若记入 seen 会让该会话之后的所有空 ID 消息
	// 都被当成重复投递而静默丢弃。调用方本就不保证 uuid 非空（例如
	// 企微回调缺少 msgid 时），因此这里不参与去重。
	dedupe := uuid != ""
	s.seenMu.Lock()
	closed := s.closed
	if closed || (dedupe && s.seen[uuid]) {
		s.seenMu.Unlock()
		if closed {
			return fmt.Errorf("session closed")
		}
		return nil
	}
	s.seenMu.Unlock()

	if s.restoreModel != "" {
		ctx, cancel := context.WithTimeout(context.Background(), modelTimeout)
		err := s.setRuntimeModel(ctx, s.restoreModel)
		cancel()
		if err != nil {
			return fmt.Errorf("无法应用此对话保存的模型 %q: %w", s.restoreModel, err)
		}
		s.restoreModel = ""
	}
	if dedupe {
		s.seenMu.Lock()
		s.seen[uuid] = true
		s.seenMu.Unlock()
	}
	if uuid == "" {
		// Keep every input correlatable, even when WeCom omitted its msgid.
		// The caller's empty id still does not participate in deduplication.
		uuid = uuidgen.NewString()
	}

	var content any = text
	if len(images) > 0 {
		blocks := make([]map[string]any, 0, len(images)+1)
		if text != "" {
			blocks = append(blocks, map[string]any{"type": "text", "text": text})
		}
		for _, path := range images {
			blocks = append(blocks, map[string]any{"type": "image", "path": path})
		}
		content = blocks
	}
	// A fast subprocess can reply before Write returns. Register first so its
	// init/result always sees the right turn, including concurrent sends.
	s.Stats().Send(uuid)
	if err := s.send(map[string]any{
		"type":    "user",
		"uuid":    uuid,
		"message": map[string]any{"role": "user", "content": content},
	}); err != nil {
		s.Stats().Died(err)
		s.seenMu.Lock()
		delete(s.seen, uuid)
		s.seenMu.Unlock()
		return err
	}
	return nil
}

func (s *Session) send(obj any) error {
	data, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.stdin == nil {
		return fmt.Errorf("session not started")
	}
	if _, err := s.stdin.Write(append(data, '\n')); err != nil {
		return err
	}
	return nil
}

// startContextPolling keeps the dashboard's context panel fresh between turns.
// The runtime only pushes context_updated while a turn runs, so the host asks
// for a snapshot every 15s when idle. Subprocesses without the capability are
// skipped silently.
func (s *Session) startContextPolling() {
	s.ctxMu.Lock()
	if s.ctxPoll != nil {
		s.ctxMu.Unlock()
		return
	}
	ticker := time.NewTicker(15 * time.Second)
	s.ctxPoll = ticker
	s.ctxMu.Unlock()
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-s.ctxDone:
				return
			case <-ticker.C:
				if s.stats.State() != StateIdle || !s.stats.Capability("context.snapshot") {
					continue
				}
				s.requestContext()
			}
		}
	}()
}

// requestContext asks the subprocess for its context composition. Only the
// observation path uses this; failures are silent because the next poll retries.
func (s *Session) requestContext() {
	id := fmt.Sprintf("obs-ctx-%d", time.Now().UnixNano())
	s.obsMu.Lock()
	s.markRequestLocked(id)
	s.obsMu.Unlock()
	if err := s.send(map[string]any{
		"type": "control_request", "request_id": id,
		"request": map[string]any{"subtype": "context.snapshot"},
	}); err != nil {
		s.obsMu.Lock()
		delete(s.ctxPollIDs, id)
		s.obsMu.Unlock()
	}
}

// observeControlResponse routes host-issued observation responses. Request IDs
// are namespaced by kind (obs-ctx-*, obs-run-*), so one handler serves both
// context polling and per-run settlement.
func (s *Session) observeControlResponse(f *wireFrame) {
	// A control_response carries the correlation ID inside "response"; the
	// top-level request_id is only used by control_request frames.
	id := f.RequestID
	if id == "" {
		id = f.Response.RequestID
	}
	if id == "" {
		return
	}
	if strings.HasPrefix(id, "control-") {
		s.controlMu.Lock()
		reply := s.controlReplies[id]
		delete(s.controlReplies, id)
		s.controlMu.Unlock()
		if reply != nil {
			msg := f.Response.Error
			if f.Response.Subtype != "success" && msg == "" {
				msg = "NekoCode 拒绝了控制请求"
			}
			reply <- controlResponse{Body: f.Response.Body, Error: msg}
		}
		return
	}
	if strings.HasPrefix(id, "obs-run-") {
		if f.Response.Subtype == "success" {
			s.applyObservedResponse(id, f.Response.Body)
		} else {
			s.applyObservedResponse(id, nil)
		}
		return
	}
	s.obsMu.Lock()
	_, wanted := s.ctxPollIDs[id]
	delete(s.ctxPollIDs, id)
	s.obsMu.Unlock()
	if !wanted {
		return
	}
	var body struct {
		Context ContextSnapshot `json:"context"`
	}
	if f.Response.Subtype != "success" || json.Unmarshal(f.Response.Body, &body) != nil {
		return
	}
	if body.Context.Budget > 0 {
		s.stats.ContextUpdated(body.Context)
	}
}

// Close 终止子进程（SIGKILL 由 CommandContext 取消触发）。
func (s *Session) Close() {
	s.seenMu.Lock()
	if s.closed {
		s.seenMu.Unlock()
		return
	}
	s.closed = true
	s.seenMu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
	s.stopObservations()
}

func (s *Session) stopObservations() {
	s.ctxOnce.Do(func() {
		if s.ctxDone != nil {
			close(s.ctxDone)
		}
	})
	s.ctxMu.Lock()
	if s.ctxPoll != nil {
		s.ctxPoll.Stop()
		s.ctxPoll = nil
	}
	s.ctxMu.Unlock()
}

// Wait waits for a started process and all its observation callbacks to exit.
// Call Close first when terminating an otherwise idle subprocess.
func (s *Session) Wait() {
	if s.done != nil {
		<-s.done
	}
}

type noopObserver struct{}

func (noopObserver) SessionStarted(int, bool)         {}
func (noopObserver) SessionID(string, map[string]any) {}
func (noopObserver) TurnFinished(TurnRecord)          {}
func (noopObserver) SessionExited(error, bool)        {}

// FlexibleString decodes a JSON string or an object carrying a "model" field.
// Protocol versions differ here: older servers report server.model as a plain
// string, newer ones embed a ModelSelection object. Decoding the object into a
// plain string fails the whole frame, which silently discarded the init frame
// and with it every advertised capability.
type FlexibleString string

// UnmarshalJSON accepts both the string and the object form.
func (f *FlexibleString) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		*f = FlexibleString(text)
		return nil
	}
	var selection struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(data, &selection); err != nil {
		return err
	}
	*f = FlexibleString(selection.Model)
	return nil
}

// String returns the decoded value.
func (f FlexibleString) String() string { return string(f) }

// reportDecodeError surfaces frames the host cannot understand instead of
// dropping them without a trace.
func reportDecodeError(err error) {
	log.Printf("[session] decode frame: %v", err)
}

// maxToolDetail bounds the argument summary shown in the activity feed. The
// feed is for orientation, not for reading file contents.
const maxToolDetail = 120

// toolArgSummary renders a tool_use input as a short single-line summary so
// the dashboard can show what a tool call is doing. Common file-oriented tools
// put their target first; anything else falls back to a compact JSON excerpt.
func toolArgSummary(input json.RawMessage) string {
	if len(input) == 0 {
		return ""
	}
	var fields map[string]any
	if err := json.Unmarshal(input, &fields); err != nil {
		return truncateDetail(compactJSON(input))
	}
	// Prefer the most informative single argument, in priority order.
	for _, key := range []string{"path", "file_path", "command", "pattern", "query", "url", "name", "prompt"} {
		if value, ok := fields[key]; ok {
			if text, ok := value.(string); ok && text != "" {
				return truncateDetail(fmt.Sprintf("%s=%s", key, text))
			}
		}
	}
	parts := make([]string, 0, len(fields))
	for key, value := range fields {
		switch v := value.(type) {
		case string:
			parts = append(parts, fmt.Sprintf("%s=%s", key, v))
		case float64, bool:
			parts = append(parts, fmt.Sprintf("%s=%v", key, v))
		case []any:
			parts = append(parts, fmt.Sprintf("%s[%d]", key, len(v)))
		}
	}
	if len(parts) == 0 {
		return truncateDetail(compactJSON(input))
	}
	sort.Strings(parts)
	return truncateDetail(strings.Join(parts, " "))
}

func compactJSON(raw json.RawMessage) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return string(raw)
	}
	return buf.String()
}

// truncateDetail clips a summary to maxToolDetail runes, keeping it on one line.
func truncateDetail(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	r := []rune(s)
	if len(r) <= maxToolDetail {
		return s
	}
	return string(r[:maxToolDetail]) + "…"
}

// Interrupt only targets the live dashboard turn. The headless interrupt
// applies to the foreground run, so serialize it with new user submissions.
func (s *Session) Interrupt(ctx context.Context, userID, runID string) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	cur := s.stats.Snapshot("").Current
	if cur == nil || !cur.Interruptible || userID == "" || runID == "" || cur.UserUUID != userID || cur.RunID != runID {
		return errors.New("当前轮次已变更或无法停止")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.controlRequest(ctx, map[string]string{"subtype": "interrupt"}, nil)
}
