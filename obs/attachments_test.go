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
