package obs

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"database/sql"
	"errors"
	"nekodispatch/cards"
	"nekodispatch/session"
)

// Conn tracks each configured connection independently.
type Conn struct {
	Mu        sync.RWMutex
	Disabled  bool
	Connected bool
	Since     time.Time
	LastError string
	botErrors map[string]bool
	bots      map[string]bool
}

func NewConn(ids []string) *Conn {
	c := &Conn{Disabled: len(ids) == 0, bots: make(map[string]bool, len(ids)), botErrors: make(map[string]bool)}
	for _, id := range ids {
		c.bots[id] = false
	}
	return c
}

// Set remains the single-connection interface for embedded dashboards.
func (c *Conn) Set(connected bool, err error) {
	if c == nil {
		return
	}
	c.Mu.Lock()
	defer c.Mu.Unlock()
	c.update(connected, err)
}

func (c *Conn) update(connected bool, err error) {
	if connected != c.Connected {
		c.Since = time.Now()
	}
	c.Connected = connected
	if err != nil {
		c.LastError = err.Error()
	} else if connected {
		c.LastError = ""
	}
}

func (c *Conn) SetBot(id string, connected bool, err error) {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	c.bots[id] = connected
	c.botErrors[id] = err != nil
	all := true
	for _, up := range c.bots {
		if !up {
			all = false
			break
		}
	}
	c.update(all, err)
}

func (c *Conn) counts() (online, total int, lastError string) {
	if c == nil {
		return 1, 1, ""
	}
	c.Mu.RLock()
	defer c.Mu.RUnlock()
	if c.Disabled {
		return 0, 0, ""
	}
	if c.bots == nil {
		if c.Connected {
			online = 1
		}
		return online, 1, c.LastError
	}
	for _, up := range c.bots {
		if up {
			online++
		}
	}
	return online, len(c.bots), c.LastError
}

// Server serves the dashboard. Chat submission is enabled separately from reads.
type Server struct {
	manifestMu     sync.Mutex
	definitionWake func()
	channelManager ChannelManager
	channelWrites  bool
	external       ExternalService
	cards          *cards.Registry
	actions        CardActions
	store          *Store
	live           *Live
	conn           *Conn
	localOnly      bool
	token          string
	start          time.Time
	// runsRoot is NekoCode's session root; turn details read their
	// conversation straight from the recorded events under it.
	runsRoot string
	assets   fs.FS
	chat     func(context.Context, string, string) (session.TurnRecord, error)
}

// EnableChat connects authenticated dashboard requests to the daemon's router.
// Configure the handler before serving requests.
func (s *Server) EnableChat(handler func(context.Context, string, string) (session.TurnRecord, error)) {
	s.chat = handler
}

// NewServer wires the dashboard. assets may be nil (API only).
func NewServer(store *Store, live *Live, conn *Conn, token, runsRoot string, assets fs.FS) *Server {
	return &Server{store: store, live: live, conn: conn, token: strings.TrimSpace(token), start: time.Now(), runsRoot: runsRoot, assets: assets}
}

type ExternalService interface {
	PreviewHook(context.Context, string, io.Reader) (cards.WebhookPlan, error)
	HookReceipts(context.Context, string) ([]cards.WebhookReceipt, error)
	Handler() http.Handler
	Enabled(cards.Card) bool
	RetryDelivery(context.Context, string, string) error
}

func (s *Server) SetExternal(service ExternalService) { s.external = service }

// Handler returns the full HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/schedules", s.handleSchedules)
	mux.HandleFunc("POST /api/schedules", s.handleSchedules)
	mux.HandleFunc("DELETE /api/schedules/{id}", s.handleSchedules)
	mux.HandleFunc("GET /api/definitions", s.handleDefinitions)
	mux.HandleFunc("POST /api/definitions", s.handleDefinitions)
	mux.HandleFunc("PUT /api/definitions/{id}", s.handleDefinitions)
	mux.HandleFunc("GET /api/definitions/{id}/runs", s.handleDefinitionRuns)
	mux.HandleFunc("POST /api/definitions/{id}/runs", s.handleDefinitionRuns)
	mux.HandleFunc("POST /api/agent-roles", s.handleRole)
	mux.HandleFunc("PUT /api/agent-roles/{id}", s.handleRole)
	mux.HandleFunc("DELETE /api/agent-roles/{id}", s.handleRole)
	mux.HandleFunc("GET /api/role-packages", s.handleRolePackages)
	mux.HandleFunc("GET /api/role-packages/{source}/{name}/manifest", s.handleRoleManifest)
	mux.HandleFunc("POST /api/role-packages/{source}/{name}/manifest", s.handleRoleManifest)
	mux.HandleFunc("DELETE /api/role-packages/{source}/{name}/manifest", s.handleRoleManifest)
	mux.HandleFunc("PUT /api/role-packages/{source}/{name}/manifest", s.handleRoleManifest)
	mux.HandleFunc("GET /api/workspaces/directories", s.handleWorkspaceDirectories)
	mux.HandleFunc("GET /api/workspaces/{id}/candidates", s.handleWorkspaceCandidates)
	mux.HandleFunc("PUT /api/sessions/{chatID}/workspace", s.handleBindWorkspace)
	mux.HandleFunc("GET /api/workspaces", s.handleWorkspaces)
	mux.HandleFunc("POST /api/workspaces", s.handleWorkspaces)
	mux.HandleFunc("POST /api/sources/webhooks/{id}/preview", s.hookDiagnostics)
	mux.HandleFunc("GET /api/sources/webhooks/{id}/receipts", s.hookDiagnostics)
	mux.HandleFunc("GET /api/sources", s.listSources)
	mux.HandleFunc("PUT /api/sources/state/{kind}/{id}", s.setSourceEnabled)
	mux.HandleFunc("POST /api/sources/connections", s.saveChannel)
	mux.HandleFunc("PUT /api/sources/connections/{kind}/{id}", s.saveChannel)
	mux.HandleFunc("GET /api/sources/connections/wecom/{id}/recipients", s.privateRecipients)
	mux.HandleFunc("PUT /api/sources/schedules/{id}/destination", s.handleSchedules)
	mux.HandleFunc("GET /api/sources/schedules/{id}/trial", s.handleScheduleTrial)
	mux.HandleFunc("POST /api/sources/schedules/{id}/trial", s.handleScheduleTrial)
	mux.HandleFunc("POST /api/sources/schedules/{id}/runs", s.handleSchedules)
	mux.HandleFunc("POST /api/sources/schedules", s.handleSchedules)
	mux.HandleFunc("PUT /api/sources/schedules/{id}/definition", s.handleSchedules)
	mux.HandleFunc("DELETE /api/sources/schedules/{id}", s.handleSchedules)
	mux.HandleFunc("GET /api/channels", s.listChannels)
	mux.HandleFunc("POST /api/channels", s.saveChannel)
	mux.HandleFunc("PUT /api/channels/{kind}/{id}", s.saveChannel)
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /metrics", s.handlePrometheus)
	mux.HandleFunc("GET /api/overview", s.handleOverview)
	mux.HandleFunc("GET /api/sessions/{chatID}/history-cleanup", s.handleHistoryCleanup)
	mux.HandleFunc("POST /api/sessions/{chatID}/history-cleanup", s.handleHistoryCleanup)
	mux.HandleFunc("PATCH /api/sessions/{chatID}/conversation", s.handleConversationChange)
	mux.HandleFunc("DELETE /api/sessions/{chatID}/conversation", s.handleConversationChange)
	mux.HandleFunc("POST /api/sessions/{chatID}/conversations", s.handleCreateConversation)
	mux.HandleFunc("GET /api/sessions/{chatID}/executions", s.handleExecutionHistory)
	mux.HandleFunc("GET /api/sessions/{chatID}/executions/{id}", s.handleExecutionResult)
	mux.HandleFunc("GET /api/sessions/{chatID}/executions/{id}/files/{file}", s.handleExecutionResult)
	mux.HandleFunc("POST /api/sessions/{chatID}/executions/{id}/handoffs", s.handleExecutionHandoff)
	mux.HandleFunc("POST /api/sessions/{chatID}/executions/{id}/review", s.handleExecutionReview)
	mux.HandleFunc("POST /api/sessions/{chatID}/executions/{id}/redeliver", s.handleRedelivery)
	mux.HandleFunc("POST /api/sessions", s.handleCreateCard)
	mux.HandleFunc("PATCH /api/sessions/{chatID}", s.handleRenameCard)
	mux.HandleFunc("DELETE /api/sessions/{chatID}", s.handleDeleteCard)
	mux.HandleFunc("GET /api/models", s.handleModels)
	mux.HandleFunc("PUT /api/sessions/{chatID}/role", s.handleSetRole)
	mux.HandleFunc("PUT /api/sessions/{chatID}/model", s.handleSetModel)
	mux.HandleFunc("GET /api/sessions", s.handleSessions)
	mux.HandleFunc("GET /api/sessions/{chatID}", s.handleSession)
	mux.HandleFunc("GET /api/sessions/{chatID}/messages", s.handleTranscript)
	mux.HandleFunc("POST /api/sessions/{chatID}/messages", s.handleMessage)
	mux.HandleFunc("POST /api/sessions/{chatID}/interrupt", s.handleInterrupt)
	mux.HandleFunc("GET /api/sessions/{chatID}/activities", s.handleActivities)
	mux.HandleFunc("GET /api/turns", s.handleTurns)
	mux.HandleFunc("GET /api/turns/{turnID}/attachments/{index}", s.handleTurnFile)
	mux.HandleFunc("PUT /api/turns/{turnID}/handling", s.handleTurnHandling)
	mux.HandleFunc("GET /api/turns/{turnID}", s.handleTurn)
	mux.HandleFunc("GET /api/events", s.handleEvents)
	mux.HandleFunc("GET /api/stream", s.handleStream)
	if s.assets != nil {
		mux.Handle("GET /", http.FileServerFS(s.assets))
	}
	if s.external == nil {
		return s.auth(mux)
	}
	root := http.NewServeMux()
	adapter := s.external.Handler()
	root.Handle("/api/external/", adapter)
	root.Handle("/api/hooks/", adapter)
	root.Handle("/.well-known/agent-card.json", adapter)
	root.Handle("/a2a/", adapter)
	root.Handle("/", s.auth(mux))
	return root
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	live, running := s.live.Counts()
	online, total, upErr := s.conn.counts()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "uptimeSec": int64(time.Since(s.start).Seconds()),
		"wecomDisabled": total == 0, "wecomConnected": total > 0 && online == total, "wecomError": upErr, "wecomOnline": online, "wecomTotal": total,
		"sessions": live, "running": running,
		"storageError": s.storageError(),
	})
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	from, to, err := statsWindow(r, 3)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ov, err := s.overview(r.Context(), from, to, overviewBuckets(to.Sub(from)))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.overviewTasks(r.Context(), &ov); err != nil {
		writeError(w, http.StatusServiceUnavailable, "读取任务统计失败")
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

// statsWindow uses the same half-open range for metrics and their drilldowns.
func statsWindow(r *http.Request, defaultHours int) (time.Time, time.Time, error) {
	now := time.Now().Truncate(time.Millisecond)
	q := r.URL.Query()
	if q.Has("from") || q.Has("to") {
		start, errStart := strconv.ParseInt(q.Get("from"), 10, 64)
		end, errEnd := strconv.ParseInt(q.Get("to"), 10, 64)
		if q.Has("hours") || errStart != nil || errEnd != nil || start < 0 || end <= start || end > now.UnixMilli() || end-start > (30*24*time.Hour).Milliseconds() {
			return time.Time{}, time.Time{}, errors.New("请选择过去的起止时间，单次最多统计 30 天")
		}
		return time.UnixMilli(start), time.UnixMilli(end), nil
	}
	hours := intParam(r, "hours", defaultHours, min(1, defaultHours), 24*30)
	if hours == 0 {
		return time.Time{}, time.Time{}, nil
	}
	return now.Add(-time.Duration(hours) * time.Hour), now, nil
}

func (s *Server) overviewTasks(ctx context.Context, ov *Overview) error {
	var owners map[string]string
	var metadata map[string]cards.Card
	var err error
	if s.cards != nil {
		ov.PendingTasks, err = s.cards.PendingTasks(ctx)
		if err != nil {
			return err
		}
		if len(ov.byRoute) > 0 {
			metadata, err = s.cards.List(ctx)
			if err != nil {
				return err
			}
			owners, err = s.cards.ThreadOwners(ctx)
			if err != nil {
				return err
			}
		}
	}
	tasks := make(map[string]TaskUsage)
	for route, usage := range ov.byRoute {
		key := owners[route]
		if key == "" {
			key = route
		}
		t := tasks[key]
		t.Key, t.Title = key, metadata[key].Title
		t.Turns += usage.Turns
		t.Tokens += usage.Tokens
		tasks[key] = t
	}
	ov.Tasks = make([]TaskUsage, 0, len(tasks))
	for _, t := range tasks {
		ov.Tasks = append(ov.Tasks, t)
	}
	sort.Slice(ov.Tasks, func(i, j int) bool {
		a, b := ov.Tasks[i], ov.Tasks[j]
		if a.Tokens != b.Tokens {
			return a.Tokens > b.Tokens
		}
		return a.Key < b.Key
	})
	for _, task := range ov.PendingTasks {
		if task.Deliveries > 0 {
			ov.FailedDeliveries = append(ov.FailedDeliveries, cards.DeliveryIssue{Key: task.Key, Title: task.Title, Count: task.Deliveries})
		}
	}
	if !s.managementAccess() {
		ov.PendingTasks = nil
	}
	return nil
}

// overviewBuckets picks a slice width that stays readable for each range the
// dashboard offers: 5-minute slices over the last 3 hours, hourly over a day,
// 3-hourly over 3 days, 6-hourly over the rest. The count is clamped so the
// chart never renders more bars than a person can tell apart.
func overviewBuckets(span time.Duration) int {
	const maxBuckets = 48
	var width time.Duration
	switch {
	case span < time.Hour:
		width = time.Minute
	case span <= 3*time.Hour:
		width = 5 * time.Minute
	case span <= 24*time.Hour:
		width = time.Hour
	case span <= 72*time.Hour:
		width = 3 * time.Hour
	default:
		width = 6 * time.Hour
	}
	buckets := int((span + width - 1) / width)
	if buckets < 1 {
		return 1
	}
	if buckets > maxBuckets {
		return maxBuckets
	}
	return buckets
}

// Apply the same workspace visibility to list, detail and streaming responses.
func (s *Server) prepareLiveSnapshot(snap *session.Snapshot) {
	if !s.managementAccess() {
		snap.CWD = ""
	}
	snap.SnapshotState = session.CheckSnapshot(s.runsRoot, snap.SessionID)
	// A new session can announce its ID before its first turn is saved.
	if snap.SnapshotState == session.SnapshotMissing && snap.Turns == 0 {
		snap.SnapshotState = ""
	}
}

func (s *Server) liveSnapshots() []session.Snapshot {
	snaps := s.live.Snapshots()
	for i := range snaps {
		s.prepareLiveSnapshot(&snaps[i])
	}
	return snaps
}

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	rows := []SessionRow{}
	var err error
	if s.store != nil {
		rows, err = s.store.Sessions(r.Context())
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	live := map[string]session.Snapshot{}
	for _, snap := range s.liveSnapshots() {
		live[snap.ChatID] = snap
	}
	type item struct {
		SessionRow
		Live *session.Snapshot `json:"live,omitempty"`
	}
	out := make([]item, 0, len(rows)+len(live))
	included := make(map[string]bool, len(rows)+len(live))
	for _, row := range rows {
		it := item{SessionRow: row}
		if snap, ok := live[row.ChatID]; ok {
			it.Live = &snap
		}
		out = append(out, it)
		included[row.ChatID] = true
	}
	for _, snap := range live {
		if !included[snap.ChatID] {
			out = append(out, item{SessionRow: SessionRow{ChatID: snap.ChatID, Model: snap.Model}, Live: &snap})
			included[snap.ChatID] = true
		}
	}
	var threadOwners map[string]string
	if s.cards != nil {
		threadOwners, err = s.cards.ThreadOwners(r.Context())
		if err != nil {
			writeError(w, 503, "无法读取对话")
			return
		}
		metadata, err := s.cards.List(r.Context())
		if err != nil {
			writeError(w, 503, "无法读取任务")
			return
		}
		// Imported routes can have a binding before their first indexed turn.
		var bindings map[string]string
		if s.actions.SessionBindings != nil {
			bindings, err = s.actions.SessionBindings()
			if err != nil {
				writeError(w, 503, "无法读取会话绑定")
				return
			}
		}
		for route, sid := range bindings {
			if sid != "" && !included[route] {
				out = append(out, item{SessionRow: SessionRow{ChatID: route}})
				included[route] = true
			}
		}
		for key := range metadata {
			if !included[key] {
				out = append(out, item{SessionRow: SessionRow{ChatID: key}})
			}
		}
		for i := range out {
			route := out[i].ChatID
			key := route
			if root := threadOwners[route]; root != "" {
				key = root
			}
			if c, ok := metadata[key]; ok {
				if !s.managementAccess() {
					c.Project = nil
				}
				out[i].Card = &c
				if sid := bindings[route]; sid != "" {
					out[i].SessionID = sid
				}
			}
		}
	}
	for i := range out {
		if out[i].Live == nil {
			out[i].SnapshotState = session.CheckSnapshot(s.runsRoot, out[i].SessionID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out, "cardManagement": s.cardWrites(), "cardWriteHint": s.cardWriteHint(), "threadOwners": threadOwners})
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	chatID := r.PathValue("chatID")
	if chatID == "" {
		writeError(w, http.StatusBadRequest, "chatId required")
		return
	}
	limit := intParam(r, "turns", 20, 1, 500)
	detail := SessionDetail{ChatID: chatID, TurnsList: []TurnView{}}
	var err error
	if s.store != nil {
		detail, err = s.store.SessionDetail(r.Context(), chatID, limit)
	} else if snap, ok := s.live.Snapshot(chatID); ok {
		detail.Live = &snap
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.cards != nil {
		c, lookupErr := s.cards.Lookup(r.Context(), chatID)
		if lookupErr == nil {
			if !s.managementAccess() {
				c.Project = nil
			} else if s.actions.WorkspacePath != nil {
				detail.WorkspacePath, _, _ = s.actions.WorkspacePath(c)
			}
			detail.Card = &c
			detail.ModelSelectionEnabled = s.cardWrites() && s.actions.Models != nil && s.actions.SetModel != nil && !c.Deleting
			if detail.ModelSelectionEnabled {
				policy, err := s.cards.ConversationRolePackage(r.Context(), chatID, c.ID)
				if err != nil {
					writeError(w, 503, "无法读取角色模型")
					return
				}
				detail.RoleModel = policy.Model
			}
			pref, err := s.cards.ConversationModelPreference(r.Context(), chatID, c.ID)
			if err != nil {
				writeError(w, 503, "无法读取对话模型")
				return
			}
			detail.ModelPreference = pref.Model
			detail.ReasoningEffortPreference = pref.ReasoningEffort
			if s.actions.BoundSession != nil {
				if id, bindErr := s.actions.BoundSession(chatID); bindErr == nil && id != "" {
					detail.SessionID = id
				}
			}
			if c.Source == cards.External {
				detail.ExternalEnabled = s.external != nil && s.external.Enabled(c)
			}
			if s.managementAccess() && (c.Source == cards.External || c.Source == cards.Dashboard) {
				if r.URL.Query().Get("results") == "latest" {
					detail.Executions, detail.PendingExecutions, err = s.cards.LatestResult(r.Context(), c.ID)
				} else {
					detail.Executions, err = s.cards.CardExecutions(r.Context(), c.ID)
				}
				if err != nil {
					writeError(w, 503, "无法读取执行记录")
					return
				}
			}
			if c.Source == cards.Dashboard || c.Source == cards.External {
				detail.Conversations, err = s.cards.Conversations(r.Context(), c)
				if err == nil && s.store != nil && len(detail.Conversations) > 1 {
					detail.ConversationCompletions, err = s.store.conversationCompletions(r.Context(), detail.Conversations)
				}
				if err != nil {
					writeError(w, 503, "无法读取对话")
					return
				}
			}
		} else if !errors.Is(lookupErr, sql.ErrNoRows) {
			writeError(w, 503, "无法读取任务")
			return
		}
	}
	if detail.Card == nil && detail.Live == nil && detail.TurnTotal == 0 && detail.SessionID == "" {
		writeError(w, http.StatusNotFound, "unknown session")
		return
	}
	if detail.Live != nil {
		s.prepareLiveSnapshot(detail.Live)
	} else {
		detail.SnapshotState = session.CheckSnapshot(s.runsRoot, detail.SessionID)
	}
	if detail.Card != nil {
		detail.CardWriteHint = s.cardWriteHint()
		detail.CardManagement = detail.CardWriteHint == ""
	}
	detail.ChatEnabled = (s.chat != nil || s.actions.Ask != nil) && s.managementAccess() && (detail.Card == nil || (!detail.Card.Deleting && (detail.Card.Source != cards.External || detail.ExternalEnabled)))
	if detail.Card != nil && detail.Card.Source == cards.Dashboard {
		available := false
		for _, conv := range detail.Conversations {
			if conv.Key == chatID {
				available = !conv.Deleting
				break
			}
		}
		detail.RoleSelectionEnabled = available && s.cardWrites() && s.actions.SetRole != nil && s.actions.RolePackages != nil
		detail.ChatEnabled = detail.ChatEnabled && available
		detail.ModelSelectionEnabled = detail.ModelSelectionEnabled && available
	}
	if detail.Card != nil && chatID != detail.Card.Key {
		handoff, err := s.cards.HandoffConversation(r.Context(), chatID, detail.Card.ID)
		if err != nil {
			writeError(w, 503, "无法读取交接对话")
			return
		}
		if handoff.ExecutionID != "" {
			detail.RoleSelectionEnabled = false
		}
		if handoff.Waiting() {
			detail.ChatEnabled = false
			detail.ModelSelectionEnabled = false
		}
		if handoff.Model != "" {
			detail.ModelPreference = handoff.Model
			detail.ModelSelectionEnabled = false
		}
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) handleActivities(w http.ResponseWriter, r *http.Request) {
	chatID := r.PathValue("chatID")
	stats, ok := s.live.Stats(chatID)
	if !ok {
		writeError(w, http.StatusNotFound, "session is not live")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"activities": stats.Activities()})
}

func (s *Server) handleTurns(w http.ResponseWriter, r *http.Request) {
	q := TurnQuery{
		ChatID: r.URL.Query().Get("chatId"),
		Limit:  intParam(r, "limit", 50, 1, 500),
		Offset: intParam(r, "offset", 0, 0, 1_000_000),
	}
	from, to, rangeErr := statsWindow(r, 0)
	if rangeErr != nil {
		writeError(w, 400, rangeErr.Error())
		return
	}
	q.From = from
	if r.URL.Query().Has("to") {
		q.To = to.Add(-time.Millisecond)
	}
	q.PendingFailures = r.URL.Query().Get("pendingFailures") == "1"
	q.FailedOnly = r.URL.Query().Get("failed") == "1"
	turns := []TurnView{}
	total := 0
	var err error
	if s.store != nil {
		turns, total, err = s.store.Turns(r.Context(), q)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"turns": turns, "total": total, "canHandleFailures": s.cardWrites()})
}

func (s *Server) handleTurnHandling(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r, s.cardWrites()) {
		return
	}
	var input struct {
		Handled *bool `json:"handled"`
	}
	if !readInput(w, r, &input, 1024) {
		return
	}
	if input.Handled == nil {
		writeError(w, 400, "缺少处理状态")
		return
	}
	result, err := s.store.db.ExecContext(r.Context(), "UPDATE turns SET failure_handled=? WHERE turn_id=? AND is_error<>0", *input.Handled, r.PathValue("turnID"))
	if err != nil {
		writeError(w, 503, "无法更新处理状态")
		return
	}
	count, err := result.RowsAffected()
	if err != nil {
		writeError(w, 503, "无法更新处理状态")
		return
	}
	if count == 0 {
		writeError(w, 404, "找不到该失败轮次")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleTurn returns one turn with its conversation content. The message text
// is read from the recorded event stream on demand rather than stored in the
// database: turns have one conversation each and the files already exist, so a
// copy in SQLite would only double the disk usage of the largest payloads.
func (s *Server) handleTurn(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("turnID")
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "history storage unavailable")
		return
	}
	turn, ok, err := s.store.Turn(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "no such turn")
		return
	}
	files, err := s.store.turnFiles(r.Context(), id)
	if err != nil {
		writeError(w, 500, "读取附件记录失败")
		return
	}
	user, assistant := readTurnMessages(s.runsRoot, turn.SessionID, turn.RunID)
	writeJSON(w, http.StatusOK, map[string]any{
		"turn": turn, "canHandleFailures": s.cardWrites(), "attachments": attachmentNames(files), "userInput": user, "assistantReply": assistant,
	})
}

func openTurnRecording(runsRoot, sessionID, runID string) (*os.File, error) {
	if runsRoot == "" || !fs.ValidPath(sessionID) || !fs.ValidPath(runID) ||
		sessionID == "." || runID == "." ||
		strings.ContainsAny(sessionID+runID, `/\`) {
		return nil, fs.ErrInvalid
	}
	path := filepath.Join(sessionID, runsSubdir, runID, "events.jsonl")
	root, err := os.OpenRoot(runsRoot)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		if err != nil {
			return nil, err
		}
		return nil, fs.ErrInvalid
	}
	return f, nil
}

// Pre-filter before decoding: tool outputs and streaming deltas can dominate
// recording size. The event type and run identity are still checked after decoding.
var transcriptMarkers = [][]byte{
	[]byte(`"input_accepted"`), []byte(`"assistant_message"`), []byte(`"tool_started"`), []byte(`"tool_blocked"`),
	[]byte(`"assistant_reset"`), []byte(`"run_done"`), []byte(`"run_failed"`), []byte(`"run_aborted"`),
}

func transcriptCandidate(line []byte) bool {
	for _, marker := range transcriptMarkers {
		if bytes.Contains(line, marker) {
			return true
		}
	}
	return false
}

// readTurnMessages extracts the user message and the settled reply from a
// turn's event stream. Empty strings mean the recording has no such events —
// pre-recording turns, or a file that was pruned.
func readTurnMessages(runsRoot, sessionID, runID string) (string, string) {
	f, err := openTurnRecording(runsRoot, sessionID, runID)
	if err != nil {
		return "", ""
	}
	defer f.Close()

	var messages recordedMessages
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for sc.Scan() {
		if !transcriptCandidate(sc.Bytes()) {
			continue
		}
		var ev runEvent
		if json.Unmarshal(sc.Bytes(), &ev) == nil && matchesRecording(sessionID, runID, ev.Session, ev.RunID) {
			messages.apply(ev)
		}
	}
	return messages.user, messages.assistant
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	events := []EventRecord{}
	var err error
	if s.store != nil {
		events, err = s.store.Events(r.Context(), intParam(r, "limit", 100, 1, maxEvents))
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

// handleStream pushes a compact live snapshot every second over SSE. The
// open session also receives coalesced activity updates between heartbeats.
func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	chatID := r.URL.Query().Get("chat")
	var focused *session.Stats
	var changes, registryChanged <-chan struct{}
	watch := func() {
		changes = nil
		if chatID != "" {
			focused, registryChanged = s.live.watchSession(chatID)
			if focused != nil {
				changes = focused.WatchActivity()
			}
		}
	}
	writeEvent := func(name string, payload any) bool {
		data, err := json.Marshal(payload)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	send := func() bool {
		snaps := s.liveSnapshots()
		running := 0
		for i := range snaps {
			if snaps[i].State == session.StateRunning || snaps[i].State == session.StateWaiting {
				running++
			}
			if snaps[i].ChatID != chatID && snaps[i].Current != nil {
				snaps[i].Current.Activities = nil
			}
		}
		payload := map[string]any{
			"at": time.Now(), "sessions": snaps,
			"liveSessions": len(snaps), "activeTurns": running,
		}
		return writeEvent("snapshot", payload)
	}
	watch()
	if !send() {
		return
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var flush <-chan time.Time
	for {
		select {
		case <-r.Context().Done():
			return
		case <-registryChanged:
			registryChanged = nil
			changes = nil
			if flush == nil {
				flush = time.After(80 * time.Millisecond)
			}
		case <-changes:
			changes = nil
			flush = time.After(80 * time.Millisecond)
		case <-flush:
			flush = nil
			watch()
			if focused != nil {
				snap := focused.Snapshot(chatID)
				s.prepareLiveSnapshot(&snap)
				if !writeEvent("activity", snap) {
					return
				}
			}
		case <-ticker.C:
			if !send() {
				return
			}
		}
	}
}

func (s *Server) handlePrometheus(w http.ResponseWriter, r *http.Request) {
	out, err := s.overview(r.Context(), time.Now().Add(-24*time.Hour), time.Now(), 24)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	live, running := s.live.Counts()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	fmt.Fprintln(w, "# HELP wecom_bot_sessions_live Headless subprocesses tracked right now.")
	fmt.Fprintln(w, "# TYPE wecom_bot_sessions_live gauge")
	fmt.Fprintf(w, "wecom_bot_sessions_live %d\n", live)
	fmt.Fprintln(w, "# HELP wecom_bot_turns_active Turns currently executing.")
	fmt.Fprintln(w, "# TYPE wecom_bot_turns_active gauge")
	fmt.Fprintf(w, "wecom_bot_turns_active %d\n", running)
	fmt.Fprintln(w, "# HELP wecom_bot_turns_24h Turns finished in the last 24 hours.")
	fmt.Fprintln(w, "# TYPE wecom_bot_turns_24h gauge")
	fmt.Fprintf(w, "wecom_bot_turns_24h %d\n", out.Turns)
	fmt.Fprintln(w, "# HELP wecom_bot_turns_failed_24h Failed turns in the last 24 hours.")
	fmt.Fprintln(w, "# TYPE wecom_bot_turns_failed_24h gauge")
	fmt.Fprintf(w, "wecom_bot_turns_failed_24h %d\n", out.FailedTurns)
	tokens := []struct {
		kind string
		val  int
	}{{"input", out.Tokens.Input}, {"cached", out.Tokens.Cached}, {"new", out.Tokens.New}, {"output", out.Tokens.Output}, {"reasoning", out.Tokens.Reasoning}}
	fmt.Fprintln(w, "# HELP wecom_bot_tokens_24h Tokens seen in the last 24 hours by kind.")
	fmt.Fprintln(w, "# TYPE wecom_bot_tokens_24h counter")
	for _, t := range tokens {
		fmt.Fprintf(w, "wecom_bot_tokens_24h{kind=\"%s\"} %d\n", t.kind, t.val)
	}
	for _, snap := range s.live.Snapshots() {
		labels := fmt.Sprintf("chat_id=%q,state=%q", snap.ChatID, snap.State)
		fmt.Fprintf(w, "wecom_bot_session_turns{%s} %d\n", labels, snap.Turns)
		fmt.Fprintf(w, "wecom_bot_session_tokens_input{%s} %d\n", labels, snap.Tokens.Input)
	}
}

func intParam(r *http.Request, name string, fallback, minV, maxV int) int {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"error": message})
}

// Serve runs the HTTP server until ctx is cancelled.
func (s *Server) Serve(ctx context.Context, addr string) error {
	s.localOnly = s.token == "" && IsLoopbackListener(addr)
	srv := &http.Server{
		Addr:              addr,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	case err := <-errCh:
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	}
}

func (s *Server) storageError() string {
	if s.store == nil {
		return "history storage unavailable; live state only"
	}
	return s.store.LastError()
}

func (s *Server) overview(ctx context.Context, from, to time.Time, buckets int) (Overview, error) {
	if s.store != nil {
		return s.store.Overview(ctx, from, to, buckets)
	}
	out := Overview{From: from, To: to, GeneratedAt: time.Now(), ModelCounts: map[string]int{}, StopReasons: map[string]int{}, Buckets: make([]Bucket, buckets)}
	width := to.Sub(from) / time.Duration(buckets)
	for i := range out.Buckets {
		out.Buckets[i].Start = from.Add(time.Duration(i) * width)
	}
	out.LiveSessions, out.ActiveTurns = s.live.Counts()
	return out, nil
}
