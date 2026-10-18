package obs

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"wecom-bot/session"
)

// Conn describes the upstream WeCom connection for /healthz.
type Conn struct {
	Mu        sync.RWMutex
	Connected bool
	Since     time.Time
	LastError string
}

// Set records a connection transition.
func (c *Conn) Set(connected bool, err error) {
	if c == nil {
		return
	}
	c.Mu.Lock()
	defer c.Mu.Unlock()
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

// Server is the read-only observability HTTP surface. It never mutates the
// bot: no controls, no input submission.
type Server struct {
	store *Store
	live  *Live
	conn  *Conn
	token string
	start time.Time
	// runsRoot is NekoCode's session root; turn details read their
	// conversation straight from the recorded events under it.
	runsRoot string
	assets   fs.FS
}

// NewServer wires the dashboard. assets may be nil (API only).
func NewServer(store *Store, live *Live, conn *Conn, token, runsRoot string, assets fs.FS) *Server {
	return &Server{store: store, live: live, conn: conn, token: strings.TrimSpace(token), start: time.Now(), runsRoot: runsRoot, assets: assets}
}

// Handler returns the full HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /metrics", s.handlePrometheus)
	mux.HandleFunc("GET /api/overview", s.handleOverview)
	mux.HandleFunc("GET /api/sessions", s.handleSessions)
	mux.HandleFunc("GET /api/sessions/{chatID}", s.handleSession)
	mux.HandleFunc("GET /api/sessions/{chatID}/activities", s.handleActivities)
	mux.HandleFunc("GET /api/turns", s.handleTurns)
	mux.HandleFunc("GET /api/turns/{turnID}", s.handleTurn)
	mux.HandleFunc("GET /api/events", s.handleEvents)
	mux.HandleFunc("GET /api/stream", s.handleStream)
	if s.assets != nil {
		mux.Handle("GET /", http.FileServerFS(s.assets))
	}
	return s.auth(mux)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	live, running := s.live.Counts()
	up := true
	upErr := ""
	if s.conn != nil {
		s.conn.Mu.RLock()
		up, upErr = s.conn.Connected, s.conn.LastError
		s.conn.Mu.RUnlock()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "uptimeSec": int64(time.Since(s.start).Seconds()),
		"wecomConnected": up, "wecomError": upErr,
		"sessions": live, "running": running,
		"storageError": s.storageError(),
	})
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	// The dashboard opens on the last 3 hours; keep the API default aligned so
	// a bare /api/overview returns the same window the page shows.
	hours := intParam(r, "hours", 3, 1, 24*30)
	to := time.Now()
	from := to.Add(-time.Duration(hours) * time.Hour)
	ov, err := s.overview(r.Context(), from, to, overviewBuckets(hours))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

// overviewBuckets picks a slice width that stays readable for each range the
// dashboard offers: 5-minute slices over the last 3 hours, hourly over a day,
// 3-hourly over 3 days, 6-hourly over the rest. The count is clamped so the
// chart never renders more bars than a person can tell apart.
func overviewBuckets(hours int) int {
	const maxBuckets = 48
	var width time.Duration
	switch {
	case hours <= 3:
		width = 5 * time.Minute
	case hours <= 24:
		width = time.Hour
	case hours <= 72:
		width = 3 * time.Hour
	default:
		width = 6 * time.Hour
	}
	buckets := int(time.Duration(hours) * time.Hour / width)
	if buckets < 1 {
		return 1
	}
	if buckets > maxBuckets {
		return maxBuckets
	}
	return buckets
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
	for _, snap := range s.live.Snapshots() {
		live[snap.ChatID] = snap
	}
	type item struct {
		SessionRow
		Live *session.Snapshot `json:"live,omitempty"`
	}
	out := make([]item, 0, len(rows)+len(live))
	seen := map[string]bool{}
	for _, row := range rows {
		it := item{SessionRow: row}
		if snap, ok := live[row.ChatID]; ok {
			it.Live = &snap
			seen[row.ChatID] = true
		}
		out = append(out, it)
	}
	for _, snap := range live {
		if !seen[snap.ChatID] {
			out = append(out, item{SessionRow: SessionRow{ChatID: snap.ChatID, Model: snap.Model}, Live: &snap})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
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
	if detail.Live == nil && detail.TurnTotal == 0 && detail.SessionID == "" {
		writeError(w, http.StatusNotFound, "unknown session")
		return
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
	hours := intParam(r, "hours", 0, 0, 24*30)
	if hours > 0 {
		q.From = time.Now().Add(-time.Duration(hours) * time.Hour)
	}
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
	writeJSON(w, http.StatusOK, map[string]any{"turns": turns, "total": total})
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
	user, assistant := readTurnMessages(s.runsRoot, turn)
	writeJSON(w, http.StatusOK, map[string]any{
		"turn": turn, "userInput": user, "assistantReply": assistant,
	})
}

// readTurnMessages extracts the user message and the settled reply from a
// turn's event stream. Empty strings mean the recording has no such events —
// pre-recording turns, or a file that was pruned.
func readTurnMessages(runsRoot string, turn TurnView) (string, string) {
	if turn.SessionID == "" || turn.RunID == "" {
		return "", ""
	}
	path := filepath.Join(runsRoot, turn.SessionID, runsSubdir, turn.RunID, "events.jsonl")
	f, err := os.Open(path)
	if err != nil {
		return "", ""
	}
	defer f.Close()

	var user, assistant string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if !bytes.Contains(line, []byte(`"input_accepted"`)) && !bytes.Contains(line, []byte(`"assistant_message"`)) {
			continue
		}
		var ev struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		var m struct {
			Content string `json:"content"`
		}
		if json.Unmarshal(ev.Payload, &m) != nil {
			continue
		}
		switch ev.Type {
		case "input_accepted":
			if user == "" {
				user = m.Content
			}
		case "assistant_message":
			assistant = m.Content
		}
	}
	return user, assistant
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	events := []EventRecord{}
	var err error
	if s.store != nil {
		events, err = s.store.Events(r.Context(), intParam(r, "limit", 100, 1, 500))
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

// handleStream pushes a compact live snapshot every second over SSE. The
// browser merges it into the page; no history is replayed, so reconnecting is
// cheap and idempotent.
func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	send := func() bool {
		live, running := s.live.Counts()
		payload := map[string]any{
			"at": time.Now(), "sessions": s.live.Snapshots(),
			"liveSessions": live, "activeTurns": running,
		}
		data, err := json.Marshal(payload)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	if !send() {
		return
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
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
	srv := &http.Server{
		Addr:              addr,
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
	out := Overview{GeneratedAt: time.Now(), ModelCounts: map[string]int{}, StopReasons: map[string]int{}, Buckets: make([]Bucket, buckets)}
	width := to.Sub(from) / time.Duration(buckets)
	for i := range out.Buckets {
		out.Buckets[i].Start = from.Add(time.Duration(i) * width)
	}
	out.LiveSessions, out.ActiveTurns = s.live.Counts()
	return out, nil
}
