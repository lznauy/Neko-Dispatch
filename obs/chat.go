package obs

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"nekodispatch/session"
	"net/http"
	"strings"
	"time"
)

func (s *Server) handleMessage(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r, (s.chat != nil || s.actions.Ask != nil) && s.managementAccess()) {
		return
	}
	chatID := r.PathValue("chatID")
	if !fs.ValidPath(chatID) || chatID == "." || strings.ContainsAny(chatID, `/\`) {
		writeError(w, http.StatusBadRequest, "无效的聊天 ID")
		return
	}
	var input chatInput
	if !readChatInput(w, r, &input) {
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	if strings.TrimSpace(input.Text) == "" && len(input.files) == 0 {
		writeError(w, 400, "请输入消息或选择附件")
		return
	}
	if len(input.files) > 0 && s.actions.Ask == nil {
		writeError(w, 400, "该会话不支持上传附件")
		return
	}
	if s.actions.Ask != nil {
		c, err := s.cards.Lookup(r.Context(), chatID)
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, 404, "找不到任务")
			return
		}
		if err != nil {
			writeError(w, 503, "无法读取任务")
			return
		}
		if input.CardID != "" && input.CardID != c.ID {
			writeError(w, 409, "任务已变更，请刷新")
			return
		}
		s.replyToChat(w, r, func(preview session.PreviewHandler) (session.TurnRecord, error) {
			return s.actions.Ask(r.Context(), chatID, c.ID, input.Text, input.files, preview)
		})
		return
	}
	// Only an existing card may be targeted, including a live-only card if
	// SQLite is unavailable. Never construct a workspace from an unknown ID.
	if _, live := s.live.Stats(chatID); !live {
		if s.store == nil {
			writeError(w, http.StatusNotFound, "找不到这个任务")
			return
		}
		var known bool
		if err := s.store.db.QueryRowContext(r.Context(), "SELECT EXISTS(SELECT 1 FROM sessions WHERE chat_id = ?)", chatID).Scan(&known); err != nil {
			writeError(w, http.StatusServiceUnavailable, "暂时无法读取会话")
			return
		}
		if !known {
			writeError(w, http.StatusNotFound, "找不到这个任务")
			return
		}
	}
	rec, err := s.chat(r.Context(), chatID, input.Text)
	if err != nil {
		if r.Context().Err() == nil {
			writeError(w, http.StatusConflict, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reply": rec.ResultText, "isError": rec.IsError, "stopReason": rec.StopReason, "turnId": rec.ID, "finishedAt": rec.FinishedAt})
}

// JSON remains the default for older clients. Streaming requests use one JSON
// object per line, and finish with an authoritative result or an error.
func (s *Server) replyToChat(w http.ResponseWriter, r *http.Request, ask func(session.PreviewHandler) (session.TurnRecord, error)) {
	streaming := r.Header.Get("Accept") == "application/x-ndjson"
	started := false
	controller := http.NewResponseController(w)
	send := func(frame any) error {
		if !started {
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Accel-Buffering", "no")
			started = true
		}
		_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
		defer controller.SetWriteDeadline(time.Time{})
		if err := json.NewEncoder(w).Encode(frame); err != nil {
			return err
		}
		return controller.Flush()
	}
	var preview session.PreviewHandler
	if streaming {
		preview = func(edits []session.TextEdit) error { return send(map[string]any{"type": "preview", "edits": edits}) }
	}
	rec, err := ask(preview)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		if started {
			_ = send(map[string]any{"type": "error", "error": err.Error()})
		} else {
			writeError(w, 409, err.Error())
		}
		return
	}
	result := map[string]any{"reply": rec.ResultText, "isError": rec.IsError, "stopReason": rec.StopReason, "turnId": rec.ID, "finishedAt": rec.FinishedAt}
	if rec.ID != "" && len(rec.Attachments) > 0 {
		result["attachments"] = attachmentNames(rec.Attachments)
	}
	if streaming {
		result["type"] = "result"
		_ = send(result)
		return
	}
	writeJSON(w, 200, result)
}

type chatInput struct {
	Text   string `json:"text"`
	CardID string `json:"cardId"`
	files  []session.Attachment
}

func readChatInput(w http.ResponseWriter, r *http.Request, in *chatInput) bool {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "multipart/form-data" {
		return readInput(w, r, in, 128<<10)
	}
	r.Body = http.MaxBytesReader(w, r.Body, session.MaxUploadBytes+(256<<10))
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			writeError(w, 413, "附件合计不能超过 32 MiB")
		} else {
			writeError(w, 400, "附件上传不完整或格式错误")
		}
		return false
	}
	form := r.MultipartForm
	in.Text = r.PostFormValue("text")
	in.CardID = r.PostFormValue("cardId")
	if len(in.Text) > 128<<10 || len(in.CardID) > 1024 {
		writeError(w, 400, "消息或任务标识过长")
		return false
	}
	files := form.File["files"]
	if len(files) > session.MaxAttachments {
		writeError(w, 400, "一次最多发送 8 个附件")
		return false
	}
	var total int64
	for _, f := range files {
		total += f.Size
		if f.Size > session.MaxAttachmentBytes || total > session.MaxUploadBytes {
			writeError(w, 413, "单个附件上限 20 MiB，合计上限 32 MiB")
			return false
		}
		in.files = append(in.files, session.Attachment{Name: f.Filename, Open: func() (io.ReadCloser, error) { return f.Open() }})
	}
	return true
}

func (s *Server) handleInterrupt(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r, s.actions.Interrupt != nil && s.cards != nil && s.managementAccess()) {
		return
	}
	var in struct {
		CardID string `json:"cardId"`
		UserID string `json:"userUuid"`
		RunID  string `json:"runId"`
	}
	if !readInput(w, r, &in, 4096) {
		return
	}
	key := r.PathValue("chatID")
	if in.CardID == "" || in.UserID == "" || in.RunID == "" || !fs.ValidPath(key) || key == "." || strings.ContainsAny(key, `/\`) {
		writeError(w, 400, "无效的轮次")
		return
	}
	c, err := s.cards.Lookup(r.Context(), key)
	if err != nil || c.ID != in.CardID || c.Deleting {
		writeError(w, 409, "任务已变更，请刷新")
		return
	}
	if err := s.actions.Interrupt(r.Context(), key, in.UserID, in.RunID); err != nil {
		writeError(w, 409, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
