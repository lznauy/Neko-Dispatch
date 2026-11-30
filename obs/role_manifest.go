package obs

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/google/uuid"
	"gopkg.in/yaml.v3"
)

const manifestLimit = 1 << 20

var packageName = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]*$")

// Refuse redirected workspace paths and pin each real subdirectory before
// accessing a manifest. No request parameter is accepted as a filesystem path.
func openRoleDir(base string, create bool, parts ...string) (*os.Root, error) {
	real, err := filepath.EvalSymlinks(base)
	if err != nil || !filepath.IsAbs(base) || real != base {
		return nil, errors.New("角色目录已移动或不可用")
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	for _, part := range parts {
		if create {
			if err := root.Mkdir(part, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				root.Close()
				return nil, err
			}
		}
		info, err := root.Lstat(part)
		if err != nil || !info.IsDir() {
			root.Close()
			return nil, errors.New("找不到角色目录")
		}
		next, err := root.OpenRoot(part)
		root.Close()
		if err != nil {
			return nil, err
		}
		got, err := next.Stat(".")
		if err != nil || !os.SameFile(info, got) {
			next.Close()
			return nil, errors.New("角色目录已变更")
		}
		root = next
	}
	return root, nil
}

func readManifest(root *os.Root) ([]byte, os.FileMode, error) {
	f, err := root.OpenFile("role.yaml", os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, errors.New("role.yaml 必须是普通文件")
	}
	data, err := io.ReadAll(io.LimitReader(f, manifestLimit+1))
	if len(data) > manifestLimit {
		return nil, 0, errors.New("角色文件超过 1 MiB")
	}
	return data, info.Mode().Perm(), err
}

// Form values are strings. Nested declarations use YAML in their own field,
// so optional lists remain distinguishable from explicitly empty lists.
var manifestTypes = map[string]string{"name": "text", "description": "text", "instructions": "text", "model": "text", "max_steps": "yaml", "tools": "yaml", "skills": "yaml", "mcp": "yaml", "run_as": "yaml", "a2a": "yaml"}

func manifestDocument(data []byte, name string) (yaml.Node, map[string]string, error) {
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	err := dec.Decode(&doc)
	if err != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode || dec.Decode(new(yaml.Node)) != io.EOF {
		return doc, nil, errors.New("需要单个 YAML 映射文档")
	}
	values := map[string]string{}
	for i := 0; i < len(doc.Content[0].Content); i += 2 {
		key, n := doc.Content[0].Content[i].Value, doc.Content[0].Content[i+1]
		switch manifestTypes[key] {
		case "text":
			var value string
			if err := n.Decode(&value); err != nil {
				return doc, nil, err
			}
			values[key] = value
		case "yaml":
			raw, err := yaml.Marshal(n)
			if err != nil {
				return doc, nil, err
			}
			values[key] = strings.TrimSuffix(string(raw), "\n")
		default:
			if key == "id" && n.Value != name {
				return doc, nil, errors.New("角色 ID 与目录不匹配")
			}
		}
	}
	return doc, values, nil
}

func applyManifestFields(doc *yaml.Node, fields map[string]string) error {
	m := doc.Content[0]
	for key, value := range fields {
		kind, ok := manifestTypes[key]
		if !ok {
			return errors.New("未知角色字段：" + key)
		}
		i := 0
		for i < len(m.Content) && m.Content[i].Value != key {
			i += 2
		}
		if value == "" {
			if i < len(m.Content) {
				m.Content = append(m.Content[:i], m.Content[i+2:]...)
			}
			continue
		}
		var next yaml.Node
		if kind == "text" {
			if err := next.Encode(value); err != nil {
				return err
			}
		} else {
			dec := yaml.NewDecoder(strings.NewReader(value))
			var nested yaml.Node
			if err := dec.Decode(&nested); err != nil || len(nested.Content) != 1 || dec.Decode(new(yaml.Node)) != io.EOF {
				return fmt.Errorf("%s 的 YAML 格式无效", key)
			}
			next = *nested.Content[0]
		}
		if i == len(m.Content) {
			m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, &next)
		} else {
			old := m.Content[i+1]
			next.HeadComment, next.LineComment, next.FootComment = old.HeadComment, old.LineComment, old.FootComment
			next.Anchor = old.Anchor
			*old = next
		}
	}
	return nil
}

func (s *Server) handleRoleManifest(w http.ResponseWriter, r *http.Request) {
	if !s.definitionAccess(w, r) {
		return
	}
	if s.actions.RolePackages == nil {
		writeError(w, 403, "角色目录不可用")
		return
	}
	source, name := r.PathValue("source"), r.PathValue("name")
	if len(name) > 255 || !packageName.MatchString(name) || (source != "user" && source != "project") {
		writeError(w, 400, "仅支持用户或项目角色包")
		return
	}
	base, err := os.UserHomeDir()
	if source == "project" {
		project, e := s.cards.Workspace(r.Context(), r.URL.Query().Get("workspace"))
		if e != nil {
			writeError(w, 400, "请选择角色所属的工作区")
			return
		}
		base = project.Path
	} else if err != nil {
		writeError(w, 500, "无法读取用户目录")
		return
	}
	creating := r.Method == http.MethodPost
	deleting := r.Method == http.MethodDelete
	if (creating || deleting) && source != "user" {
		writeError(w, 400, "角色管理仅支持创建和删除用户角色")
		return
	}
	var root *os.Root
	var data []byte
	perm := os.FileMode(0600)
	if creating {
		data, err = yaml.Marshal(map[string]any{"schema_version": 2, "id": name})
	} else {
		root, err = openRoleDir(base, false, ".nekocode", "roles", name)
		if err != nil {
			writeError(w, 404, err.Error())
			return
		}
		defer root.Close()
		data, perm, err = readManifest(root)
	}
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	version := fmt.Sprintf("%x", sha256.Sum256(data))
	doc, fields, err := manifestDocument(data, name)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]any{"fields": fields, "version": version, "path": filepath.Join(root.Name(), "role.yaml")})
		return
	}
	var patch struct {
		Version string
		Fields  map[string]string
	}
	if !readInput(w, r, &patch, 6*manifestLimit) {
		return
	}
	if !creating && version != patch.Version {
		writeError(w, 409, "角色文件已变更，请重新打开")
		return
	}
	if deleting {
		s.manifestMu.Lock()
		defer s.manifestMu.Unlock()
		err := s.cards.RemoveUserPackage(r.Context(), "user/"+name, func() error {
			return archiveRolePackage(base, name, data)
		})
		if err != nil {
			writeError(w, 409, err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := applyManifestFields(&doc, patch.Fields); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	raw, err := yaml.Marshal(&doc)
	if err != nil || len(raw) > manifestLimit {
		writeError(w, 400, "无法生成有效的角色文件，或文件超过 1 MiB")
		return
	}
	// Use the configured NekoCode parser on an isolated candidate. Discovery
	// checks manifest rules without launching the role or its MCP services.
	tmp, err := os.MkdirTemp("", "nekodispatch-role-check-")
	if err != nil {
		writeError(w, 500, err.Error())
		return
	}
	defer os.RemoveAll(tmp)
	parent := filepath.Join(tmp, ".nekocode", "roles", name)
	if err = os.MkdirAll(parent, 0700); err == nil {
		err = os.WriteFile(filepath.Join(parent, "role.yaml"), raw, 0600)
	}
	if err != nil {
		writeError(w, 500, err.Error())
		return
	}
	catalog, err := s.actions.RolePackages(r.Context(), tmp)
	if err != nil {
		writeError(w, 503, err.Error())
		return
	}
	if !catalog.CanStart("project/" + name) {
		msg := catalog.Errors["project/"+name]
		if msg == "" {
			msg = "NekoCode 未识别角色包"
		}
		writeError(w, 400, strings.ReplaceAll(msg, filepath.Join(parent, "role.yaml"), "role.yaml"))
		return
	}
	s.manifestMu.Lock()
	defer s.manifestMu.Unlock()
	if creating {
		parent, err := openRoleDir(base, true, ".nekocode", "roles")
		if err != nil {
			writeError(w, 500, err.Error())
			return
		}
		defer parent.Close()
		if err := parent.Mkdir(name, 0700); err != nil {
			if errors.Is(err, os.ErrExist) {
				writeError(w, 409, "角色标识已存在，请更换标识")
				return
			}
			writeError(w, 500, err.Error())
			return
		}
		root, err = openRoleDir(base, false, ".nekocode", "roles", name)
		if err != nil {
			parent.Remove(name)
			writeError(w, 500, err.Error())
			return
		}
		defer root.Close()
		defer parent.Remove(name) // Only an empty directory from a failed create can be removed.
	} else {
		// Re-open by name: a concurrent deletion may have moved the original directory.
		live, err := openRoleDir(base, false, ".nekocode", "roles", name)
		if err != nil {
			writeError(w, 409, "角色目录已变更，请重新打开")
			return
		}
		defer live.Close()
		root = live
		current, mode, err := readManifest(root)
		if err != nil || mode != perm || !bytes.Equal(current, data) {
			writeError(w, 409, "角色文件已变更，请重新打开后编辑")
			return
		}
	}
	stage := ".role-" + uuid.NewString() + ".tmp"
	f, err := root.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		defer root.Remove(stage)
		_, err = f.Write(raw)
		if err == nil {
			err = f.Chmod(perm)
		}
		if err == nil {
			err = f.Sync()
		}
		err = errors.Join(err, f.Close())
		if err == nil {
			err = root.Rename(stage, "role.yaml")
		}
	}
	if err != nil {
		writeError(w, 500, err.Error())
		return
	}
	if creating {
		writeJSON(w, http.StatusCreated, map[string]string{"id": "user/" + name})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Move the entire package out of discovery in one rename. Its local skills and
// other user files travel with the manifest and can be recovered together.
func archiveRolePackage(base, name string, expected []byte) error {
	config, err := openRoleDir(base, false, ".nekocode")
	if err != nil {
		return err
	}
	defer config.Close()
	archive, err := openRoleDir(base, true, ".nekocode", "removed-roles")
	if err != nil {
		return err
	}
	defer archive.Close()
	root, err := openRoleDir(base, false, ".nekocode", "roles", name)
	if err != nil {
		return err
	}
	defer root.Close()
	data, _, err := readManifest(root)
	if err != nil || !bytes.Equal(data, expected) {
		return errors.New("角色文件已变更，请重新打开")
	}
	return config.Rename(filepath.Join("roles", name), filepath.Join("removed-roles", uuid.NewString()))
}
