package obs

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

type cleanupTurn struct {
	Sequence   int64  `json:"sequence"`
	ID         string `json:"id"`
	FinishedAt int64  `json:"finishedAt"`
}

// Check each component separately. An inaccessible root, invalid ID or a
// symlink is not evidence that a recording directory has been removed.
func recordingDirMissing(root *os.Root, sessionID, runID string) (bool, error) {
	for _, id := range []string{sessionID, runID} {
		if !fs.ValidPath(id) || id == "." || strings.ContainsAny(id, `/\`) {
			return false, nil
		}
	}
	path := ""
	for _, part := range []string{sessionID, runsSubdir, runID} {
		path = filepath.Join(path, part)
		info, err := root.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if !info.IsDir() {
			return false, nil
		}
	}
	return false, nil
}

func (s *Server) handleHistoryCleanup(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r, s.cardWrites()) {
		return
	}
	ctx := r.Context()
	chat := r.PathValue("chatID")
	in := struct {
		CardID   string `json:"cardId"`
		Revision string `json:"revision"`
	}{CardID: r.URL.Query().Get("cardId")}
	if r.Method == http.MethodPost && !readInput(w, r, &in, 2048) {
		return
	}
	card, err := s.cards.Lookup(ctx, chat)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		writeError(w, 503, "无法读取任务")
		return
	}
	if err != nil || card.ID != in.CardID || card.Deleting {
		writeError(w, 409, "任务已变更")
		return
	}
	root, err := os.OpenRoot(s.runsRoot)
	if err != nil {
		writeError(w, 503, "无法检查录制目录")
		return
	}
	defer root.Close()
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		writeError(w, 503, "无法读取轮次记录")
		return
	}
	defer tx.Rollback()
	turns, err := cleanupCandidates(r, tx, root, chat)
	if err != nil {
		writeError(w, 503, "无法检查失效轮次")
		return
	}
	payload, err := json.Marshal(turns)
	if err != nil {
		writeError(w, 500, "无法读取轮次记录")
		return
	}
	digest := sha256.Sum256(payload)
	revision := hex.EncodeToString(digest[:])
	if r.Method == http.MethodGet {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, map[string]any{"turns": turns, "revision": revision})
		return
	}
	if in.Revision != revision {
		writeError(w, 409, "候选轮次已变化，请重新检查")
		return
	}
	for _, turn := range turns {
		if _, err = tx.ExecContext(ctx, "DELETE FROM turns WHERE chat_id=? AND id=?", chat, turn.Sequence); err != nil {
			writeError(w, 503, "清理轮次失败")
			return
		}
	}
	if _, err = tx.ExecContext(ctx, recountSessionSQL+" WHERE chat_id=?", chat); err != nil {
		writeError(w, 503, "清理轮次失败")
		return
	}
	if err = tx.Commit(); err != nil {
		writeError(w, 503, "清理轮次失败")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func cleanupCandidates(r *http.Request, tx *sql.Tx, root *os.Root, chat string) ([]cleanupTurn, error) {
	rows, err := tx.QueryContext(r.Context(), `SELECT id,turn_id,finished_at,session_id,run_id FROM turns t
		WHERE chat_id=? AND NOT EXISTS (SELECT 1 FROM turn_files f WHERE f.turn_id=t.turn_id)
		ORDER BY finished_at,id`, chat)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	turns := []cleanupTurn{}
	for rows.Next() {
		var turn cleanupTurn
		var sid, rid string
		if err := rows.Scan(&turn.Sequence, &turn.ID, &turn.FinishedAt, &sid, &rid); err != nil {
			return nil, err
		}
		missing, err := recordingDirMissing(root, sid, rid)
		if err != nil {
			return nil, err
		}
		if missing {
			turns = append(turns, turn)
		}
	}
	return turns, rows.Err()
}
