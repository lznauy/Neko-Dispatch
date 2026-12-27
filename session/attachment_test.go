package session

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDashboardAttachmentPaths(t *testing.T) {
	s, pipe := newBufferedPipeSession(t)
	s.opts.Dir = t.TempDir()
	attachment := func(name, data string) Attachment {
		return Attachment{Name: name, Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(data)), nil }}
	}
	files := []Attachment{attachment("../note.txt", "原文"), attachment("note.txt", "另一份"), attachment("图", "GIF89a")}
	if err := s.submitQuestion("id", "", files, &replyDestination{}); err != nil {
		t.Fatal(err)
	}
	var f struct {
		Content []struct{ Type, Text, Path string }
	}
	if err := json.NewDecoder(pipe).Decode(&f); err != nil {
		t.Fatal(err)
	}
	blocks := f.Content
	if len(blocks) != 2 || blocks[1].Type != "image" || !strings.Contains(blocks[0].Text, "图片 1：图") {
		t.Fatal(blocks)
	}
	folder := filepath.Dir(blocks[1].Path)
	for i, name := range []string{"01-note.txt", "02-note.txt", "03-图"} {
		rel := filepath.Join(folder, name)
		if !filepath.IsLocal(rel) || (i < 2 && !strings.Contains(blocks[0].Text, filepath.ToSlash(rel))) {
			t.Fatal(rel, blocks)
		}
		got, err := os.ReadFile(filepath.Join(s.opts.Dir, rel))
		if err != nil || string(got) != []string{"原文", "另一份", "GIF89a"}[i] {
			t.Fatal(name, err)
		}
	}
	if err := s.submitQuestion("bad", "", []Attachment{files[0], attachment("..", "x")}, &replyDestination{}); err == nil {
		t.Fatal("invalid filename accepted")
	}
	entries, err := os.ReadDir(s.opts.Dir)
	if err != nil || len(entries) != 1 {
		t.Fatal("partial batch left behind", entries, err)
	}
}

func TestDashboardAttachmentsUseAttachmentDirWithoutPollutingWorkspace(t *testing.T) {
	s, pipe := newBufferedPipeSession(t)
	s.opts.Dir = t.TempDir()
	s.opts.AttachmentDir = filepath.Join(t.TempDir(), "attachments", "dialog-1")
	attachment := func(name, data string) Attachment {
		return Attachment{Name: name, Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(data)), nil }}
	}
	files := []Attachment{attachment("notes.txt", "原文"), attachment("shot.gif", "GIF89a")}
	if err := s.submitQuestion("id-att", "请检查", files, &replyDestination{}); err != nil {
		t.Fatal(err)
	}
	var f struct {
		Content []struct{ Type, Text, Path string }
	}
	if err := json.NewDecoder(pipe).Decode(&f); err != nil {
		t.Fatal(err)
	}
	if len(f.Content) != 2 || f.Content[1].Type != "image" {
		t.Fatalf("unexpected content blocks: %+v", f.Content)
	}
	if !filepath.IsAbs(f.Content[1].Path) {
		t.Fatalf("expected absolute image path inside AttachmentDir, got %q", f.Content[1].Path)
	}
	relImg, err := filepath.Rel(s.opts.AttachmentDir, f.Content[1].Path)
	if err != nil || !filepath.IsLocal(relImg) {
		t.Fatalf("image path %q escaped AttachmentDir %q", f.Content[1].Path, s.opts.AttachmentDir)
	}
	batchDir := filepath.Dir(f.Content[1].Path)
	wantNote := filepath.ToSlash(filepath.Join(batchDir, "01-notes.txt"))
	if !strings.Contains(f.Content[0].Text, `文件："`+wantNote+`"`) {
		t.Fatalf("text missing absolute file reference %q: %q", wantNote, f.Content[0].Text)
	}
	if entries, err := os.ReadDir(s.opts.Dir); err != nil || len(entries) != 0 {
		t.Fatalf("workspace was polluted by attachments: entries=%v err=%v", entries, err)
	}
	if got, err := os.ReadFile(filepath.Join(batchDir, "01-notes.txt")); err != nil || string(got) != "原文" {
		t.Fatalf("stored note mismatch: %q err=%v", got, err)
	}
	if got, err := os.ReadFile(f.Content[1].Path); err != nil || string(got) != "GIF89a" {
		t.Fatalf("stored image mismatch: %q err=%v", got, err)
	}
}

func TestPortableAttachmentNames(t *testing.T) {
	for in, want := range map[string]string{
		"项目 预算.xlsx": "项目 预算.xlsx", "C:\\fakepath\\résumé.pdf": "résumé.pdf",
		"周报:第二版?.docx. ": "周报_第二版_.docx", "con.txt": "_con.txt",
		"Lpt².xlsx": "_Lpt².xlsx", "photo#1.png": "photo#1.png",
		"👩‍💻.txt": "👩_💻.txt",
	} {
		got, err := PortableAttachmentName(in)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v, want %q", in, got, err, want)
		}
	}
	long, err := PortableAttachmentName(strings.Repeat("报告", 150) + ".pdf")
	if err != nil || len(long) > 240 || !strings.HasSuffix(long, ".pdf") || !utf8.ValidString(long) {
		t.Fatal(long, err)
	}
}
