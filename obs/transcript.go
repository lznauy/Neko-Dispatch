package obs

import (
	"context"
	"encoding/json"
	"net/http"

	"nekodispatch/session"
)

type transcriptTurn struct {
	StopReason     string   `json:"stopReason,omitempty"`
	Sequence       int64    `json:"sequence"`
	ID             string   `json:"id"`
	StartedAt      int64    `json:"startedAt,omitempty"`
	FinishedAt     int64    `json:"finishedAt"`
	UserInput      string   `json:"userInput,omitempty"`
	AssistantReply string   `json:"assistantReply,omitempty"`
	IsError        bool     `json:"isError,omitempty"`
	Error          string   `json:"error,omitempty"`
	Attachments    []string `json:"attachments,omitempty"`
	sessionID      string
	runID          string
}

// Pages share the ordering of the detail view. Anchor the first page to its
// observed head so a concurrent completion does not shift earlier pages.
func (s *Store) transcriptPage(ctx context.Context, chat, through, before, after string, limit int) ([]transcriptTurn, string, error) {
	query := `SELECT t.id, t.turn_id, t.started_at, t.finished_at, t.session_id, t.run_id, t.is_error, t.stop_reason, t.error, COALESCE(f.manifest,'')
		FROM turns t LEFT JOIN turn_files f ON f.turn_id=t.turn_id WHERE t.chat_id=?`
	args := []any{chat}
	const anchor = ` (SELECT finished_at, id FROM turns WHERE chat_id=? AND turn_id=?)`
	if before != "" {
		query += " AND (t.finished_at,t.id) <" + anchor
		args = append(args, chat, before)
	} else if through != "" {
		query += " AND (t.finished_at,t.id) <=" + anchor
		args = append(args, chat, through)
	}
	if after != "" {
		query += " AND (t.finished_at,t.id) >" + anchor
		args = append(args, chat, after)
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY t.finished_at DESC,t.id DESC LIMIT ?", append(args, limit+1)...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	turns := []transcriptTurn{}
	for rows.Next() {
		if len(turns) == limit {
			return turns, turns[limit-1].ID, nil
		}
		var turn transcriptTurn
		var manifest string
		if err := rows.Scan(&turn.Sequence, &turn.ID, &turn.StartedAt, &turn.FinishedAt, &turn.sessionID, &turn.runID, &turn.IsError, &turn.StopReason, &turn.Error, &manifest); err != nil {
			return nil, "", err
		}
		if manifest != "" {
			var files []session.StoredAttachment
			if err := json.Unmarshal([]byte(manifest), &files); err != nil {
				return nil, "", err
			}
			turn.Attachments = attachmentNames(files)
		}
		turns = append(turns, turn)
	}
	return turns, "", rows.Err()
}

func (s *Server) handleTranscript(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "history storage unavailable")
		return
	}
	q := r.URL.Query()
	turns, next, err := s.store.transcriptPage(r.Context(), r.PathValue("chatID"), q.Get("through"), q.Get("before"), q.Get("after"), intParam(r, "limit", 20, 1, 50))
	if err != nil {
		writeError(w, 500, "读取对话记录失败")
		return
	}
	for i := range turns {
		if r.Context().Err() != nil {
			return
		}
		t := &turns[i]
		t.UserInput, t.AssistantReply = readTurnMessages(s.runsRoot, t.sessionID, t.runID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"turns": turns, "next": next})
}
