package session

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxAttachments     = 8
	MaxAttachmentBytes = 20 << 20
	MaxUploadBytes     = 32 << 20
)

type Attachment struct {
	Name string
	Open func() (io.ReadCloser, error)
}

// StoredAttachment identifies the exact bytes accepted with a turn. The
// filesystem path and digest are private to the daemon.
type StoredAttachment struct {
	Name, Path, SHA256 string
}

// PortableAttachmentName derives a download name usable on Windows, macOS and Linux.
func PortableAttachmentName(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", fmt.Errorf("附件名称无效")
	}
	name := path.Base(strings.ReplaceAll(raw, "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimRight(name, " .")
	if name == "" || name == "/" {
		return "", fmt.Errorf("附件名称无效")
	}
	stem, _, _ := strings.Cut(name, ".")
	device := strings.ToUpper(strings.TrimRight(stem, " "))
	switch device {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		name = "_" + name
	default:
		if strings.HasPrefix(device, "COM") || strings.HasPrefix(device, "LPT") {
			if suffix := []rune(device[3:]); len(suffix) == 1 && strings.ContainsRune("0123456789¹²³", suffix[0]) {
				name = "_" + name
			}
		}
	}
	// Leave room for the workspace sequence prefix. Truncate on rune boundaries.
	if len(name) > 240 {
		ext := path.Ext(name)
		if len(ext) > 32 {
			ext = ""
		}
		stem := strings.TrimSuffix(name, ext)
		for len(stem)+len(ext) > 240 {
			_, n := utf8.DecodeLastRuneInString(stem)
			stem = stem[:len(stem)-n]
		}
		name = strings.TrimRight(stem, " .") + ext
	}
	return name, nil
}

// Each send gets a new private directory under AttachmentDir (when configured)
// so uploads never pollute the worker workspace; it falls back to the worker
// cwd when AttachmentDir is unset. Files survive browser disconnects so
// resumed turns and downloads can still use their paths.
func (s *Session) sendAttachmentsLocked(id, text string, files []Attachment) error {
	if len(files) == 0 {
		return s.sendImageLocked(id, text, nil)
	}
	base := s.opts.AttachmentDir
	useAttachmentDir := base != ""
	if useAttachmentDir {
		if err := os.MkdirAll(base, 0700); err != nil {
			return fmt.Errorf("创建附件目录失败: %w", err)
		}
	} else {
		base = s.opts.Dir
		if base == "" {
			base = "."
		}
	}
	dir, err := os.MkdirTemp(base, "attachments-")
	if err != nil {
		return fmt.Errorf("创建附件目录失败: %w", err)
	}
	accepted := false
	defer func() {
		if !accepted {
			_ = os.RemoveAll(dir)
		}
	}()
	var images, refs []string
	stored := make([]StoredAttachment, 0, len(files))
	for i, f := range files {
		name, err := PortableAttachmentName(f.Name)
		if err != nil {
			return err
		}
		path := filepath.Join(dir, fmt.Sprintf("%02d-%s", i+1, name))
		isImage, digest, err := saveAttachment(path, f)
		if err != nil {
			return fmt.Errorf("保存附件 %q 失败: %w", name, err)
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		stored = append(stored, StoredAttachment{Name: name, Path: absolute, SHA256: digest})
		var imagePath, fileRef string
		if useAttachmentDir {
			imagePath = absolute
			fileRef = filepath.ToSlash(absolute)
		} else {
			rel, err := filepath.Rel(base, path)
			if err != nil {
				return err
			}
			imagePath = filepath.ToSlash(rel)
			fileRef = imagePath
		}
		if isImage {
			images = append(images, imagePath)
			refs = append(refs, fmt.Sprintf("图片 %d：%s", len(images), name))
		} else {
			refs = append(refs, "文件："+strconv.Quote(fileRef))
		}
	}
	if text != "" {
		text += "\n\n"
	}
	text += strings.Join(refs, "\n")
	s.replyMu.Lock()
	if d := s.replies[id]; d != nil {
		d.attachments = stored
	}
	s.replyMu.Unlock()
	if err := s.sendImageLocked(id, text, images); err != nil {
		return err
	}
	accepted = true
	return nil
}

func saveAttachment(path string, f Attachment) (bool, string, error) {
	src, err := f.Open()
	if err != nil {
		return false, "", err
	}
	defer src.Close()
	reader := bufio.NewReader(src)
	head, err := reader.Peek(512)
	if err != nil && err != io.EOF {
		return false, "", err
	}
	kind := http.DetectContentType(head)
	dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return false, "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(reader, MaxAttachmentBytes+1))
	closeErr := dst.Close()
	if err != nil {
		return false, "", err
	}
	if n > MaxAttachmentBytes {
		return false, "", fmt.Errorf("附件超过 20 MiB")
	}
	return kind == "image/png" || kind == "image/jpeg" || kind == "image/webp" || kind == "image/gif", hex.EncodeToString(h.Sum(nil)), closeErr
}
