package obs

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"strconv"
	"strings"
	"time"

	"nekodispatch/cards"
	"nekodispatch/session"
)

func (s *Server) resultTask(w http.ResponseWriter, r *http.Request) (cards.Card, bool) {
	if !s.managementAccess() {
		writeError(w, 403, "执行结果仅对本机或已认证的管理面板开放")
		return cards.Card{}, false
	}
	if s.cards == nil {
		writeError(w, 503, "任务存储暂不可用")
		return cards.Card{}, false
	}
	c, err := s.cards.Lookup(r.Context(), r.PathValue("chatID"))
	if errors.Is(err, sql.ErrNoRows) || err == nil && c.Deleting {
		writeError(w, 404, "找不到该任务")
		return cards.Card{}, false
	}
	if err != nil {
		writeError(w, 503, "无法读取任务")
		return cards.Card{}, false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return c, true
}

func (s *Server) handleExecutionHistory(w http.ResponseWriter, r *http.Request) {
	c, ok := s.resultTask(w, r)
	if !ok {
		return
	}
	var before int64
	if param := r.URL.Query().Get("before"); param != "" {
		n, err := strconv.ParseInt(param, 10, 64)
		if err != nil || n <= 0 {
			writeError(w, 400, "无效的历史位置")
			return
		}
		before = n
	}
	rows, err := s.cards.ExecutionHistory(r.Context(), c.ID, before, r.URL.Query().Get("pending") == "1")
	if err != nil {
		writeError(w, 503, "无法读取执行历史")
		return
	}
	var next int64
	if len(rows) > cards.ResultPageSize {
		rows = rows[:cards.ResultPageSize]
		next = rows[len(rows)-1].Cursor
	}
	writeJSON(w, 200, map[string]any{"title": c.Title, "executions": rows, "next": next})
}

type writtenFile struct {
	Path string `json:"path"`
	ID   string `json:"id,omitempty"`
	Size int    `json:"size"`
}

// Read only the payload captured by the completed tool call. The model's path
// is a display label and is never opened on the host. Keep only metadata for
// the list and at most one requested version's bytes on download.
func scanWrittenFiles(ctx context.Context, reader io.Reader, turn TurnView, wanted map[string]bool, maxBytes int) ([]writtenFile, map[string]string, error) {
	var files []writtenFile
	bodies := make(map[string]string)
	positions := make(map[string]int)
	captured := 0
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<10), 8<<20)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		line := scanner.Bytes()
		if !bytes.Contains(line, []byte(`"tool_completed"`)) {
			continue
		}
		var ev struct {
			Type    string `json:"type"`
			Session string `json:"session_id"`
			Run     string `json:"run_id"`
			Payload struct {
				Tool         string          `json:"tool_name"`
				Actor        string          `json:"subagent_id"`
				IsError      bool            `json:"is_error"`
				NonExecution json.RawMessage `json:"non_execution"`
				Input        json.RawMessage `json:"input"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil, nil, err
		}
		p := ev.Payload
		if ev.Type != "tool_completed" || ev.Run != turn.RunID || (ev.Session != "" && ev.Session != turn.SessionID) {
			continue
		}
		if p.IsError || len(p.NonExecution) > 0 || (p.Tool != "write" && p.Tool != "edit") {
			continue
		}
		var input struct {
			Path    string          `json:"path"`
			Content *string         `json:"content"`
			Reuse   json.RawMessage `json:"reuse"`
		}
		if json.Unmarshal(p.Input, &input) != nil || input.Path == "" {
			continue
		}
		file := writtenFile{Path: input.Path}
		key := p.Actor + "\x00" + input.Path
		if p.Tool == "write" && input.Content != nil && len(input.Reuse) == 0 {
			hash := sha256.New()
			io.WriteString(hash, key+"\x00")
			io.WriteString(hash, *input.Content)
			file.ID = hex.EncodeToString(hash.Sum(nil))
			file.Size = len(*input.Content)
			if wanted[file.ID] {
				if _, present := bodies[file.ID]; !present && maxBytes > 0 {
					captured += file.Size
					if captured > maxBytes {
						return nil, nil, cards.ErrHandoffSize
					}
				}
				bodies[file.ID] = *input.Content
			}
		}
		if i, ok := positions[key]; ok {
			files[i] = file
		} else {
			positions[key] = len(files)
			files = append(files, file)
		}
	}
	return files, bodies, scanner.Err()
}

// Ignore missing recordings on the result page. A handoff requesting a file must match its exact recorded version.
func (s *Server) executionFiles(ctx context.Context, e *cards.ExecutionResult, wanted map[string]bool, maxBytes int) ([]writtenFile, map[string]string, bool, error) {
	if e.Turn == "" || s.store == nil {
		return nil, nil, false, nil
	}
	turn, ok, err := s.store.Turn(ctx, e.Turn)
	if err != nil {
		return nil, nil, false, err
	}
	if !ok || turn.ChatID != e.Key {
		e.Turn = ""
		return nil, nil, false, nil
	}
	f, err := openTurnRecording(s.runsRoot, turn.SessionID, turn.RunID)
	if err != nil {
		return nil, nil, false, nil
	}
	defer f.Close()
	files, bodies, err := scanWrittenFiles(ctx, f, turn, wanted, maxBytes)
	if errors.Is(err, cards.ErrHandoffSize) {
		return nil, nil, false, err
	}
	if err != nil {
		return nil, nil, false, nil
	}
	return files, bodies, true, nil
}

func (s *Server) handleExecutionResult(w http.ResponseWriter, r *http.Request) {
	c, ok := s.resultTask(w, r)
	if !ok {
		return
	}
	e, err := s.cards.ExecutionResult(r.Context(), c.ID, r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, 404, "找不到该任务的执行记录")
		return
	}
	if err != nil {
		writeError(w, 503, "无法读取执行结果")
		return
	}
	want := r.PathValue("file")
	files, bodies, recorded, err := s.executionFiles(r.Context(), &e, map[string]bool{want: want != ""}, 0)
	if err != nil {
		writeError(w, 503, "无法读取轮次")
		return
	}
	if want != "" {
		for _, f := range files {
			if body, ok := bodies[want]; f.ID == want && ok {
				name, err := session.PortableAttachmentName(f.Path)
				if err != nil {
					name = "output.txt"
				}
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("X-Content-Type-Options", "nosniff")
				w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
				http.ServeContent(w, r, name, time.Time{}, strings.NewReader(body))
				return
			}
		}
		writeError(w, 404, "找不到该执行的文件版本")
		return
	}
	links, err := s.cards.HandoffInfo(r.Context(), e)
	if err != nil {
		writeError(w, 503, "无法读取交接记录")
		return
	}
	materials, err := s.cards.ExecutionMaterials(r.Context(), e.ID)
	if err != nil {
		writeError(w, 503, "无法读取本次输入材料")
		return
	}
	canHandoff := s.canHandoff(c) && e.Status == "completed"
	writeJSON(w, 200, map[string]any{"materials": materials, "handoff": links, "canHandoff": canHandoff, "execution": e, "files": files, "recorded": recorded, "cardId": c.ID, "title": c.Title, "canReview": s.cardWrites(), "canRedeliver": s.cardWrites() && (e.Source == "schedule" || (s.external != nil && s.external.Enabled(c)))})
}

func (s *Server) handleExecutionReview(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r, s.cardWrites()) {
		return
	}
	c, ok := s.resultTask(w, r)
	if !ok {
		return
	}
	var in struct {
		CardID string `json:"cardId"`
		Note   string `json:"note"`
	}
	if !readInput(w, r, &in, 4096) {
		return
	}
	if c.ID != in.CardID {
		writeError(w, 409, "任务已变更，请刷新")
		return
	}
	err := s.cards.ReviewInterruption(r.Context(), c.ID, r.PathValue("id"), in.Note)
	if errors.Is(err, cards.ErrConflict) {
		writeError(w, 409, "请填写 1 至 500 字的核实结论，并确认该执行仍待核实")
		return
	}
	if err != nil {
		writeError(w, 503, "核实结论保存失败")
		return
	}
	writeJSON(w, 200, map[string]bool{"reviewed": true})
}

func (s *Server) canHandoff(c cards.Card) bool {
	return s.cardWrites() && (c.Source == cards.Dashboard || (c.Source == cards.External && s.external != nil && s.external.Enabled(c)))
}

func (s *Server) handleExecutionHandoff(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r, s.cardWrites()) {
		return
	}
	c, ok := s.resultTask(w, r)
	if !ok {
		return
	}
	var in cards.HandoffInput
	if !readInput(w, r, &in, 128<<10) {
		return
	}
	if in.CardID != c.ID {
		writeError(w, 409, "任务已变更，请刷新")
		return
	}
	if err := in.Normalize(); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	parent := r.PathValue("id")
	old, found, err := s.cards.ExistingHandoff(r.Context(), parent, in)
	if err != nil {
		handoffError(w, err)
		return
	}
	if found {
		writeJSON(w, 200, old)
		return
	}
	if !s.canHandoff(c) {
		writeError(w, 409, "该任务的执行来源不可用")
		return
	}
	e, err := s.cards.ExecutionResult(r.Context(), c.ID, parent)
	if err != nil {
		handoffError(w, err)
		return
	}
	if e.Status != "completed" {
		writeError(w, 409, "完成执行后可交接结果")
		return
	}
	role, err := s.selectedTaskRole(r.Context(), in.RoleID, "", c.Key)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	var files []cards.HandoffFile
	if len(in.FileIDs) > 0 {
		wanted := make(map[string]bool, len(in.FileIDs))
		for _, id := range in.FileIDs {
			wanted[id] = true
		}
		manifest, bodies, _, err := s.executionFiles(r.Context(), &e, wanted, cards.MaxHandoffBytes)
		if err != nil {
			handoffError(w, err)
			return
		}
		paths := make(map[string]string)
		for _, f := range manifest {
			paths[f.ID] = f.Path
		}
		for _, id := range in.FileIDs {
			path, ok := paths[id]
			body, hasBody := bodies[id]
			if !ok || !hasBody {
				writeError(w, 409, "选中的文件版本不可用，请刷新后重新选择")
				return
			}
			files = append(files, cards.HandoffFile{ID: id, Path: path, Body: body})
		}
	}
	receipt, err := s.cards.Handoff(r.Context(), parent, in, files, role)
	if err != nil {
		handoffError(w, err)
		return
	}
	if s.definitionWake != nil {
		s.definitionWake()
	}
	writeJSON(w, 202, receipt)
}

func handoffError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, cards.ErrDefinition), errors.Is(err, cards.ErrHandoff), errors.Is(err, cards.ErrHandoffSize):
		writeError(w, 400, err.Error())
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, 404, "找不到该任务的执行记录")
	case errors.Is(err, cards.ErrConflict):
		writeError(w, 409, "交接请求或执行状态已变更，请刷新后重试")
	default:
		writeError(w, 503, "无法读取或保存交接，请稍后重试")
	}
}
