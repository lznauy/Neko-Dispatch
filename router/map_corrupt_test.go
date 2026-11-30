package router

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// A truncated map must never be read as "no bindings": the next save would
// replace every existing link with that single entry.
func TestCorruptSessionMapIsNotOverwritten(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, sessionMapFile)
	corrupt := `{"chat-a":"sess-1","chat-b":"sess-`
	if err := os.WriteFile(path, []byte(corrupt), 0o644); err != nil {
		t.Fatal(err)
	}

	r := New(Options{DataDir: dataDir}, nil)
	if got, err := r.loadSessionID("chat-a"); err == nil || got != "" {
		t.Fatalf("loadSessionID on a corrupt map = %q, want empty", got)
	}
	r.saveSessionID("chat-new", "sess-new")

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != corrupt {
		t.Fatalf("corrupt file was rewritten: %s", body)
	}
}

// Writes must not leave a half-written file if they are interrupted; the
// temporary file is renamed into place.
func TestSaveSessionMapIsAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, sessionMapFile)

	r := New(Options{DataDir: dir}, nil)
	r.saveSessionID("chat-a", "sess-1")
	r.saveSessionID("chat-b", "sess-2")

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("written map is not valid JSON: %v (%s)", err, body)
	}
	if got["chat-a"] != "sess-1" || got["chat-b"] != "sess-2" {
		t.Fatalf("map = %v", got)
	}
	// No temporary files are left behind.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != sessionMapFile {
			t.Fatalf("stray file left in the data dir: %s", e.Name())
		}
	}
}

// A corrupt legacy file must not be migrated over a good target.
func TestCorruptLegacyMapIsSkipped(t *testing.T) {
	legacyDir := t.TempDir()
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(legacyDir, sessionMapFile), []byte(`{"chat":`), 0o644); err != nil {
		t.Fatal(err)
	}

	r := New(Options{WorkDirBase: legacyDir, DataDir: dataDir}, nil)
	if got := r.SessionOwners(); len(got) != 0 {
		t.Fatalf("owners from a corrupt legacy map = %v", got)
	}
	if _, err := os.Stat(filepath.Join(dataDir, sessionMapFile)); !os.IsNotExist(err) {
		t.Fatal("a corrupt legacy map was migrated to the data dir")
	}
}
