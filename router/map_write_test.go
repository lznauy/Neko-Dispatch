package router

import (
	"context"
	"errors"
	"io"
	"testing"

	"nekodispatch/obs"
	"nekodispatch/session"
)

type failingMapFile struct {
	writeErr, syncErr, closeErr error
	short, closed               bool
}

func (f *failingMapFile) Write(p []byte) (int, error) {
	if f.short {
		return len(p) - 1, nil
	}
	return len(p), f.writeErr
}
func (f *failingMapFile) Sync() error  { return f.syncErr }
func (f *failingMapFile) Close() error { f.closed = true; return f.closeErr }
func TestSessionMapWritePreservesFailures(t *testing.T) {
	boom := errors.New("disk failure")
	for _, tc := range []struct {
		name string
		file failingMapFile
		want error
	}{
		{"write", failingMapFile{writeErr: boom}, boom},
		{"sync", failingMapFile{syncErr: boom}, boom},
		{"close", failingMapFile{closeErr: boom}, boom},
		{"short", failingMapFile{short: true}, io.ErrShortWrite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := writeAndSync(&tc.file, []byte("map")); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if !tc.file.closed {
				t.Fatal("temporary file was not closed")
			}
		})
	}
}
func TestStartFailureRemovesLiveSession(t *testing.T) {
	live := obs.NewLive()
	r := New(Options{Session: session.Options{Bin: "/nonexistent/nekocode"}, DataDir: t.TempDir()}, nil)
	r.SetObservability(nil, live)
	if _, err := r.sessionFor(context.Background(), "chat"); err == nil {
		t.Fatal("expected start failure")
	}
	if _, ok := live.Stats("chat"); ok {
		t.Fatal("failed process remains in live registry")
	}
}
