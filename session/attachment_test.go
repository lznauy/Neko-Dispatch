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
		Message struct {
			Content []struct{ Type, Text, Path string }
		}
	}
	if err := json.NewDecoder(pipe).Decode(&f); err != nil {
		t.Fatal(err)
	}
	blocks := f.Message.Content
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
