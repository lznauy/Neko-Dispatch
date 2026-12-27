package obs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"nekodispatch/session"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

type attachmentWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// A manifest is generated from the upload, never from model output or paths
// in recorded message text. Replay of old turns cannot overwrite it.
func saveTurnFiles(ctx context.Context, w attachmentWriter, chat string, rec session.TurnRecord) error {
	if len(rec.Attachments) == 0 || rec.ID == "" {
		return nil
	}
	data, err := json.Marshal(rec.Attachments)
	if err != nil {
		return err
	}
	_, err = w.ExecContext(ctx, `INSERT INTO turn_files(turn_id,chat_id,finished_at,manifest) VALUES(?,?,?,?) ON CONFLICT(turn_id) DO NOTHING`, rec.ID, chat, rec.FinishedAt.UnixMilli(), string(data))
	return err
}

// PublishTurnFiles makes the download available before the optional observe.run
// settlement. The router still holds the submission reservation during this write.
func (s *Store) PublishTurnFiles(ctx context.Context, chat string, rec session.TurnRecord) error {
	return saveTurnFiles(ctx, s.db, chat, rec)
}

func (s *Store) turnFiles(ctx context.Context, id string) ([]session.StoredAttachment, error) {
	var data string
	err := s.db.QueryRowContext(ctx, "SELECT manifest FROM turn_files WHERE turn_id=?", id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var files []session.StoredAttachment
	err = json.Unmarshal([]byte(data), &files)
	return files, err
}

func attachmentNames(files []session.StoredAttachment) []string {
	names := make([]string, len(files))
	for i, f := range files {
		names[i] = f.Name
	}
	return names
}

func (s *Store) scanManagedAttachmentBatches(rows *sql.Rows) (map[string]bool, error) {
	batches := map[string]bool{}
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var files []session.StoredAttachment
		if json.Unmarshal([]byte(data), &files) != nil {
			continue
		}
		for _, f := range files {
			rel, err := filepath.Rel(s.attachmentRoot, filepath.Dir(f.Path))
			if err != nil || !filepath.IsLocal(rel) {
				continue
			}
			slashRel := filepath.ToSlash(rel)
			parts := strings.Split(slashRel, "/")
			if len(parts) == 2 && strings.HasPrefix(parts[1], "attachments-") {
				batches[slashRel] = true
			}
		}
	}
	return batches, rows.Err()
}

func (s *Store) collectExpiredAttachmentBatches(cutoff int64) []string {
	if s.attachmentRoot == "" {
		return nil
	}
	rows, err := s.db.Query(`SELECT manifest FROM turn_files WHERE finished_at < ?`, cutoff)
	if err != nil {
		return nil
	}
	defer rows.Close()
	seen, err := s.scanManagedAttachmentBatches(rows)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(seen))
	for rel := range seen {
		out = append(out, filepath.FromSlash(rel))
	}
	return out
}

func (s *Store) removeAttachmentBatches(batches []string) {
	if s.attachmentRoot == "" {
		return
	}
	root, err := os.OpenRoot(s.attachmentRoot)
	if err != nil {
		return
	}
	defer root.Close()
	for _, rel := range batches {
		info, err := root.Lstat(rel)
		if err != nil || !info.IsDir() {
			continue
		}
		_ = root.RemoveAll(rel)
	}
}

func (s *Store) referencedAttachmentBatches() (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT manifest FROM turn_files`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return s.scanManagedAttachmentBatches(rows)
}

// pruneAttachmentFiles removes expired IM images under <attachmentRoot>/<route>/images/
// and unreferenced orphan <attachmentRoot>/<route>/attachments-* directories older than cutoff.
func (s *Store) pruneAttachmentFiles(cutoffMillis int64) {
	if s.attachmentRoot == "" {
		return
	}
	referenced, refErr := s.referencedAttachmentBatches()
	root, err := os.OpenRoot(s.attachmentRoot)
	if err != nil {
		return
	}
	defer root.Close()
	rootFile, err := root.Open(".")
	if err != nil {
		return
	}
	routes, readErr := rootFile.ReadDir(-1)
	rootFile.Close()
	if readErr != nil {
		return
	}
	for _, route := range routes {
		routeInfo, err := root.Lstat(route.Name())
		if err != nil || !routeInfo.IsDir() {
			continue
		}
		routeRoot, err := root.OpenRoot(route.Name())
		if err != nil {
			continue
		}
		routeFile, err := routeRoot.Open(".")
		if err != nil {
			routeRoot.Close()
			continue
		}
		entries, err := routeFile.ReadDir(-1)
		routeFile.Close()
		if err != nil {
			routeRoot.Close()
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			info, err := routeRoot.Lstat(name)
			if err != nil || !info.IsDir() {
				continue
			}
			if name == "images" {
				imgRoot, err := routeRoot.OpenRoot(name)
				if err != nil {
					continue
				}
				if dirFile, err := imgRoot.Open("."); err == nil {
					imgEntries, imgReadErr := dirFile.ReadDir(-1)
					dirFile.Close()
					if imgReadErr == nil {
						for _, img := range imgEntries {
							fi, err := imgRoot.Lstat(img.Name())
							if err != nil || !fi.Mode().IsRegular() {
								continue
							}
							if fi.ModTime().UnixMilli() < cutoffMillis {
								_ = imgRoot.Remove(img.Name())
							}
						}
					}
				}
				imgRoot.Close()
				continue
			}
			if refErr == nil && strings.HasPrefix(name, "attachments-") {
				rel := route.Name() + "/" + name
				if !referenced[rel] && info.ModTime().UnixMilli() < cutoffMillis {
					_ = routeRoot.RemoveAll(name)
				}
			}
		}
		routeRoot.Close()
	}
}

func (s *Server) handleTurnFile(w http.ResponseWriter, r *http.Request) {
	if !s.managementAccess() {
		writeError(w, 403, "当前面板未开启附件下载")
		return
	}
	if s.store == nil {
		writeError(w, 503, "附件记录暂时不可用")
		return
	}
	files, err := s.store.turnFiles(r.Context(), r.PathValue("turnID"))
	if err != nil {
		writeError(w, 500, "读取附件记录失败")
		return
	}
	i, err := strconv.Atoi(r.PathValue("index"))
	if err != nil || i < 0 || i >= len(files) {
		writeError(w, 404, "找不到此附件")
		return
	}
	f := files[i]
	root, err := os.OpenRoot(filepath.Dir(f.Path))
	if err != nil {
		writeError(w, 404, "原附件已移走")
		return
	}
	defer root.Close()
	name := filepath.Base(f.Path)
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > session.MaxAttachmentBytes {
		writeError(w, 404, "原附件不可用")
		return
	}
	// The worker can replace an attachment between lookup and open.
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		writeError(w, 404, "原附件不可用")
		return
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) || opened.Size() > session.MaxAttachmentBytes {
		writeError(w, 404, "原附件不可用")
		return
	}
	data, err := io.ReadAll(io.LimitReader(file, session.MaxAttachmentBytes+1))
	digest := sha256.Sum256(data)
	if err != nil || len(data) > session.MaxAttachmentBytes || hex.EncodeToString(digest[:]) != f.SHA256 {
		writeError(w, 409, "原附件内容已变更")
		return
	}
	contentType, disposition := "application/octet-stream", "attachment"
	if r.URL.Query().Get("preview") == "1" {
		switch detected := http.DetectContentType(data); detected {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
			contentType, disposition = detected, "inline"
		default:
			writeError(w, http.StatusUnsupportedMediaType, "此附件不支持图片预览")
			return
		}
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": f.Name}))
	http.ServeContent(w, r, f.Name, opened.ModTime(), bytes.NewReader(data))
}
