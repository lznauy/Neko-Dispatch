// Package session 管理一个群聊对应的独立会话：一个 nekocode --headless 子进程，
// 通过 NDJSON over stdio 双向通信（协议见 NekoCode docs/STREAM_JSON.md）。
package session

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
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
	// Bin 是 nekocode CLI 可执行文件路径（如 nekocode-tui）。
	Bin string
	// Dir 是子进程工作目录（每个会话可独立，实现状态隔离）。
	Dir string
	// ResumeSessionID 非空时以 --resume 恢复已有会话。
	ResumeSessionID string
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

	writeMu   sync.Mutex
	seenMu    sync.Mutex
	seen      map[string]bool // user message uuid 去重
	pid       int
	sessionMu sync.Mutex
	sessionID string // 当前会话 ID，从子进程帧中提取

	// sendMu keeps input registration in the same order as user frames on stdin.
	sendMu sync.Mutex

	// 观测侧：空闲时定期拉取 context.snapshot；只记录请求，响应在读到
	// control_response 时按 id 归并。run 结算请求复用同一通道。
	ctxMu      sync.Mutex
	ctxPollIDs map[string]struct{}
	ctxPoll    *time.Ticker
	ctxDone    chan struct{}
	ctxOnce    sync.Once
	done       chan struct{}
	settleWG   sync.WaitGroup

	// obsMu 保护按 run_id 等待的 observe.run 响应。
	obsMu        sync.Mutex
	pendingRuns  map[string]*pendingRun
	runByRequest map[string]*pendingRun

	closed bool
}

// New 创建但并不启动会话。observerFor 在 Stats 创建之后调用，因此观察者
// 总能拿到与 Session 相同的 Stats；返回 nil 表示不观察。
func New(opts Options, observerFor func(*Stats) Observer) *Session {
	if opts.Bin == "" {
		opts.Bin = "nekocode-tui"
	}
	s := &Session{
		seen: make(map[string]bool), stats: NewStats(),
		ctxPollIDs: make(map[string]struct{}), ctxDone: make(chan struct{}),
		pendingRuns: make(map[string]*pendingRun), runByRequest: make(map[string]*pendingRun),
	}
	if observerFor != nil {
		opts.Observer = observerFor(s.stats)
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
	if s.opts.ResumeSessionID != "" {
		args = append(args, "--resume", s.opts.ResumeSessionID)
	}
	cmd := exec.CommandContext(runCtx, s.opts.Bin, args...)
	if s.opts.Dir != "" {
		cmd.Dir = s.opts.Dir
	}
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
	Type            string          `json:"type"`
	Subtype         string          `json:"subtype"`
	RequestID       string          `json:"request_id"`
	SessionID       string          `json:"session_id"`
	UserMessageUUID string          `json:"user_message_uuid"`
	RunID           string          `json:"run_id"`
	Model           string          `json:"model"`
	CWD             string          `json:"cwd"`
	Version         string          `json:"nekocode_version"`
	EventType       string          `json:"event_type"`
	Payload         json.RawMessage `json:"payload"`
	Result          string          `json:"result"`
	IsError         bool            `json:"is_error"`
	Fatal           bool            `json:"fatal"`
	Error           string          `json:"error"`
	RejectedUUID    *string         `json:"rejected_uuid"`
	DurationMS      int64           `json:"duration_ms"`
	StopReason      string          `json:"stop_reason"`
	StepCount       int             `json:"step_count"`
	Usage           *Usage          `json:"nekocode_usage"`
	Errors          []string        `json:"errors"`
	Capabilities    []string        `json:"capabilities"`
	Server          struct {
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
	} `json:"response"`
	Message struct {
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
		if id := f.boundSessionID(); id != "" {
			s.setSessionID(id)
		}
		s.observe(&f, line, onFrame)
	}
	return sc.Err()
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
	case "assistant":
		for _, blk := range f.Message.Content {
			switch blk.Type {
			case "tool_use":
				detail := toolArgSummary(blk.Input)
				s.stats.ToolStarted(blk.ID, blk.Name, detail)
			case "text":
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
		s.beginRunObservation(rec, onFrame)
	case "control_request":
		s.answerControl(raw)
	case "control_response":
		s.observeControlResponse(f)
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
		s.stats.Started(f.RunID, model, "thinking")
	case "session_changed":
		s.stats.SetSession(f.SessionID, nil)
		obs.SessionID(f.SessionID, nil)
	case "nekocode_event":
		s.observeEvent(f, obs)
	case "error":
		if f.RejectedUUID != nil && s.stats.Reject(*f.RejectedUUID) {
			s.seenMu.Lock()
			delete(s.seen, *f.RejectedUUID)
			s.seenMu.Unlock()
			s.deliver(onFrame, TurnRecord{IsError: true, ResultText: "输入被拒绝: " + firstNonEmpty(f.Error, "请稍后重试。")})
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
		resp["response"] = map[string]any{"behavior": "allow"}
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

// SendImage 提交一轮用户输入，可附带本地图片文件（相对子进程工作目录的
// 路径，由调用方保证文件已落盘）。图片以 image content block 传递，
// headless 端按 [Image #N] marker 约定挂进运行时附件信封。
func (s *Session) SendImage(uuid, text string, images []string) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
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
	if dedupe {
		s.seen[uuid] = true
	}
	s.seenMu.Unlock()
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
	s.obsMu.Lock()
	_, wanted := s.ctxPollIDs[id]
	delete(s.ctxPollIDs, id)
	s.obsMu.Unlock()
	if !wanted {
		return
	}
	if strings.HasPrefix(id, "obs-run-") {
		if f.Response.Subtype != "success" {
			return
		}
		s.applyObservedResponse(id, f.Response.Body)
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
