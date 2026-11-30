package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// SnapshotFileState describes the manifest on disk, independently of whether
// a headless process is alive. Presence alone cannot verify its contents.
type SnapshotFileState string

const (
	SnapshotPresent     SnapshotFileState = "present"
	SnapshotMissing     SnapshotFileState = "missing"
	SnapshotIncomplete  SnapshotFileState = "incomplete"
	SnapshotUnavailable SnapshotFileState = "unavailable"
	SnapshotInvalidID   SnapshotFileState = "invalid_id"
)

func CheckSnapshot(root, id string) SnapshotFileState {
	if id == "" {
		return ""
	}
	if strings.TrimSpace(id) == "" || id == "." || id == ".." || filepath.Base(id) != id || strings.ContainsAny(id, `/\`) {
		return SnapshotInvalidID
	}
	if root == "" {
		return ""
	}
	dir := filepath.Join(root, id)
	path := filepath.Join(dir, "session.json")
	info, err := os.Stat(path)
	if err == nil && info.Mode().IsRegular() {
		f, openErr := os.Open(path)
		if openErr == nil {
			_ = f.Close()
			return SnapshotPresent
		}
		err = openErr
	}
	if errors.Is(err, os.ErrNotExist) {
		// Current NekoCode can still repair its manifest on the next save
		// from the owning process when the commit header survives.
		if _, err := os.Stat(filepath.Join(dir, "session.commit.json")); err == nil {
			return SnapshotIncomplete
		} else if !errors.Is(err, os.ErrNotExist) {
			return SnapshotUnavailable
		}
		if base, err := os.Stat(root); err == nil && base.IsDir() {
			return SnapshotMissing
		}
	}
	return SnapshotUnavailable
}
