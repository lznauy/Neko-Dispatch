package obs

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"mime"
	"nekodispatch/session"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDownloadUploadedAttachment(t *testing.T) {
	store, live := newTestStore(t)
	s := NewServer(store, live, nil, "test-token", "", nil)
	name := "项目 Résumé.xlsx"
	path := filepath.Join(t.TempDir(), name)
	body := []byte{'P', 'K', 0, 0xff, '\r', '\n'}
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	rec := sampleTurn("sid/run", time.Now(), false)
	rec.Attachments = []session.StoredAttachment{{Path: path, Name: name, SHA256: fmt.Sprintf("%x", sha256.Sum256(body))}}
	if err := store.insertTurnContext(t.Context(), "card", rec); err != nil {
		t.Fatal(err)
	}
	rec.Attachments = nil
	if err := store.insertTurnContext(t.Context(), "card", rec); err != nil {
		t.Fatal(err)
	}
	get := func(index, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/api/turns/sid%2Frun/attachments/"+index, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if w := get("0", ""); w.Code != http.StatusUnauthorized {
		t.Fatal(w.Code)
	}
	w := get("0", "test-token")
	disp, params, err := mime.ParseMediaType(w.Header().Get("Content-Disposition"))
	if err != nil || disp != "attachment" || params["filename"] != name || w.Code != 200 || !bytes.Equal(w.Body.Bytes(), body) {
		t.Fatal(w.Code, w.Header(), w.Body, err)
	}
	if w := get("0?preview=1", "test-token"); w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("preview accepted a spreadsheet: %d", w.Code)
	}
	if w := get("1", "test-token"); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if w := get("0", "test-token"); w.Code != 409 {
		t.Fatal(w.Code)
	}
	// A missing upload can be recreated by the worker as a directory.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if w := get("0", "test-token"); w.Code != http.StatusNotFound {
		t.Fatal(w.Code)
	}
	if err := store.DeleteCardHistory(t.Context(), "card"); err != nil {
		t.Fatal(err)
	}
	if w := get("0", "test-token"); w.Code != 404 {
		t.Fatal(w.Code)
	}
	image := []byte("\x89PNG\r\n\x1a\n")
	imagePath := filepath.Join(t.TempDir(), "picture.png")
	if err := os.WriteFile(imagePath, image, 0600); err != nil {
		t.Fatal(err)
	}
	rec.Attachments = []session.StoredAttachment{{Path: imagePath, Name: "picture.png", SHA256: fmt.Sprintf("%x", sha256.Sum256(image))}}
	if err := store.PublishTurnFiles(t.Context(), "card", rec); err != nil {
		t.Fatal(err)
	}
	preview := get("0?preview=1", "test-token")
	if preview.Code != 200 || preview.Header().Get("Content-Type") != "image/png" || !bytes.Equal(preview.Body.Bytes(), image) {
		t.Fatalf("invalid image preview: %d %v", preview.Code, preview.Header())
	}
}

func TestPruneRemovesExpiredManagedAttachments(t *testing.T) {
	store, _ := newTestStore(t)
	attRoot := filepath.Join(t.TempDir(), "attachments")
	store.SetAttachmentRoot(attRoot)

	oldBatch := filepath.Join(attRoot, "chat-1", "attachments-old")
	freshBatch := filepath.Join(attRoot, "chat-1", "attachments-fresh")
	legacyBatch := filepath.Join(t.TempDir(), "attachments-legacy")
	for _, dir := range []string{oldBatch, freshBatch, legacyBatch} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	oldFile := filepath.Join(oldBatch, "01-old.png")
	freshFile := filepath.Join(freshBatch, "01-fresh.png")
	legacyFile := filepath.Join(legacyBatch, "01-legacy.png")
	for _, p := range []string{oldFile, freshFile, legacyFile} {
		if err := os.WriteFile(p, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	oldTurn := sampleTurn("sid/old", time.Now().AddDate(0, 0, -100), false)
	oldTurn.Attachments = []session.StoredAttachment{{Path: oldFile, Name: "old.png", SHA256: "a"}}
	if err := store.insertTurnContext(t.Context(), "chat-1", oldTurn); err != nil {
		t.Fatal(err)
	}
	legacyTurn := sampleTurn("sid/legacy", time.Now().AddDate(0, 0, -100), false)
	legacyTurn.Attachments = []session.StoredAttachment{{Path: legacyFile, Name: "legacy.png", SHA256: "b"}}
	if err := store.insertTurnContext(t.Context(), "chat-1", legacyTurn); err != nil {
		t.Fatal(err)
	}
	freshTurn := sampleTurn("sid/fresh", time.Now(), false)
	freshTurn.Attachments = []session.StoredAttachment{{Path: freshFile, Name: "fresh.png", SHA256: "c"}}
	if err := store.insertTurnContext(t.Context(), "chat-1", freshTurn); err != nil {
		t.Fatal(err)
	}

	store.Prune(90)

	if _, err := os.Stat(oldBatch); !os.IsNotExist(err) {
		t.Fatalf("expired managed attachment batch survived prune: %v", err)
	}
	if _, err := os.Stat(freshFile); err != nil {
		t.Fatalf("fresh attachment batch was removed: %v", err)
	}
	if _, err := os.Stat(legacyFile); err != nil {
		t.Fatalf("legacy workspace attachment outside attachmentRoot was removed: %v", err)
	}

	// Expired WeCom images under <attachmentRoot>/<route>/images/ are also pruned.
	imgDir := filepath.Join(attRoot, "chat-1", "images")
	if err := os.MkdirAll(imgDir, 0700); err != nil {
		t.Fatal(err)
	}
	oldImg := filepath.Join(imgDir, "old.jpg")
	freshImg := filepath.Join(imgDir, "fresh.jpg")
	for _, p := range []string{oldImg, freshImg} {
		if err := os.WriteFile(p, []byte("jpg"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().AddDate(0, 0, -100)
	if err := os.Chtimes(oldImg, past, past); err != nil {
		t.Fatal(err)
	}
	orphanOld := filepath.Join(attRoot, "chat-1", "attachments-orphan-old")
	orphanFresh := filepath.Join(attRoot, "chat-1", "attachments-orphan-fresh")
	for _, dir := range []string{orphanOld, orphanFresh} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "01-x.txt"), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(orphanOld, past, past); err != nil {
		t.Fatal(err)
	}
	store.Prune(90)
	if _, err := os.Stat(oldImg); !os.IsNotExist(err) {
		t.Fatalf("expired wecom image survived prune: %v", err)
	}
	if _, err := os.Stat(freshImg); err != nil {
		t.Fatalf("fresh wecom image was removed: %v", err)
	}
	if _, err := os.Stat(orphanOld); !os.IsNotExist(err) {
		t.Fatalf("expired orphan attachment batch survived prune: %v", err)
	}
	if _, err := os.Stat(orphanFresh); err != nil {
		t.Fatalf("fresh orphan attachment batch was removed: %v", err)
	}
	if _, err := os.Stat(freshFile); err != nil {
		t.Fatalf("referenced fresh attachment batch was removed: %v", err)
	}
}
