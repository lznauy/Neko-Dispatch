package daemon

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDataDirLockReleasedOnClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".daemon.lock")
	open := func() *os.File {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	first := open()
	defer first.Close()
	second := open()
	defer second.Close()
	if err := lockDataDir(first); err != nil {
		t.Fatal(err)
	}
	if err := lockDataDir(second); err == nil {
		t.Fatal("second owner acquired lock")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := lockDataDir(second); err != nil {
		t.Fatal("could not acquire released lock", err)
	}
}
