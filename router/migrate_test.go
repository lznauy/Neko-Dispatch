package router

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// writeLegacyMap plants a pre-DataDir session map in the working area.
func writeLegacyMap(t *testing.T, dir string, m map[string]string) string {
	t.Helper()
	path := filepath.Join(dir, sessionMapFile)
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// Upgrading must not lose conversations: a mapping that still lives beside the
// workspace is migrated into the data directory on first read.
func TestSessionMapMigratesToDataDir(t *testing.T) {
	legacyDir := t.TempDir()
	dataDir := t.TempDir()
	legacy := writeLegacyMap(t, legacyDir, map[string]string{
		"chat-a": "sess-1",
		"chat-b": "sess-2",
	})

	r := New(Options{WorkDirBase: legacyDir, DataDir: dataDir}, nil)

	if got, err := r.loadSessionID("chat-a"); err != nil || got != "sess-1" {
		t.Fatalf("loadSessionID = %q, want sess-1", got)
	}

	// The data directory now holds the mapping.
	target := filepath.Join(dataDir, sessionMapFile)
	body, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("migrated map missing: %v", err)
	}
	var migrated map[string]string
	if err := json.Unmarshal(body, &migrated); err != nil {
		t.Fatal(err)
	}
	if len(migrated) != 2 || migrated["chat-b"] != "sess-2" {
		t.Fatalf("migrated map = %v", migrated)
	}

	// The original stays in place so a revert still works.
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("legacy map was removed: %v", err)
	}
}

// Once migrated, the data directory is authoritative: edits there win over a
// stale legacy file.
func TestSessionMapDataDirWins(t *testing.T) {
	legacyDir := t.TempDir()
	dataDir := t.TempDir()
	writeLegacyMap(t, legacyDir, map[string]string{"chat": "old-session"})

	// Simulate an already-migrated installation.
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	current := map[string]string{"chat": "new-session"}
	body, _ := json.Marshal(current)
	if err := os.WriteFile(filepath.Join(dataDir, sessionMapFile), body, 0o644); err != nil {
		t.Fatal(err)
	}

	r := New(Options{WorkDirBase: legacyDir, DataDir: dataDir}, nil)
	if got, err := r.loadSessionID("chat"); err != nil || got != "new-session" {
		t.Fatalf("loadSessionID = %q, want the data dir value", got)
	}
}

// A write after migration must land in the data directory, not the legacy one.
func TestSessionMapWritesGoToDataDir(t *testing.T) {
	legacyDir := t.TempDir()
	dataDir := t.TempDir()
	writeLegacyMap(t, legacyDir, map[string]string{"chat": "sess-old"})

	r := New(Options{WorkDirBase: legacyDir, DataDir: dataDir}, nil)
	r.saveSessionID("chat-new", "sess-new")

	body, err := os.ReadFile(filepath.Join(dataDir, sessionMapFile))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	// Both the migrated entry and the new one are present.
	if got["chat"] != "sess-old" || got["chat-new"] != "sess-new" {
		t.Fatalf("map = %v", got)
	}
}

// SessionOwners drives the history rebuild, so it must see migrated entries.
func TestSessionOwnersAfterMigration(t *testing.T) {
	legacyDir := t.TempDir()
	dataDir := t.TempDir()
	writeLegacyMap(t, legacyDir, map[string]string{"chat-a": "sess-1"})

	r := New(Options{WorkDirBase: legacyDir, DataDir: dataDir}, nil)
	owners := r.SessionOwners()
	if owners["sess-1"] != "chat-a" {
		t.Fatalf("owners = %v", owners)
	}
}

// Without a DataDir the legacy location stays the write target.
func TestSessionMapLegacyWithoutDataDir(t *testing.T) {
	legacyDir := t.TempDir()
	r := New(Options{WorkDirBase: legacyDir}, nil)

	r.saveSessionID("chat", "sess-1")
	body, err := os.ReadFile(filepath.Join(legacyDir, sessionMapFile))
	if err != nil {
		t.Fatalf("write did not reach the legacy path: %v", err)
	}
	var got map[string]string
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got["chat"] != "sess-1" {
		t.Fatalf("map = %v", got)
	}
	if got, err := r.loadSessionID("chat"); err != nil || got != "sess-1" {
		t.Fatalf("loadSessionID = %q", got)
	}
}

func TestAmbiguousBindingDoesNotChooseAnOwner(t *testing.T) {
	dir := t.TempDir()
	writeLegacyMap(t, dir, map[string]string{"one": "shared", "two": "shared", "three": "shared", "independent": "own"})
	r := New(Options{DataDir: dir}, nil)
	if owner := r.SessionOwners()["shared"]; owner != "" {
		t.Errorf("rebuild assigned shared history to %q", owner)
	}
	if owner := r.SessionOwners()["own"]; owner != "independent" {
		t.Errorf("lost independent owner %q", owner)
	}
}
