package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"nekodispatch/cards"
	"nekodispatch/session"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoleManifestScopedPatch(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("HOME", home)
	reg, err := cards.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	w, err := reg.RegisterWorkspace(ctx, "Project", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const initial = "# role\nschema_version: 2\nid: reader\ndescription: old\ninstructions: Read\ntools: [] # keep\nskills: [{use: builtin/check}]\n"
	for _, base := range []string{home, w.Path} {
		dir := filepath.Join(base, ".nekocode", "roles", "reader")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "role.yaml"), []byte(initial), 0640); err != nil {
			t.Fatal(err)
		}
	}
	store, live := newTestStore(t)
	s := NewServer(store, live, nil, "test", "", nil)
	s.SetCards(reg, CardActions{Ask: func(context.Context, string, string, string, []session.Attachment, session.PreviewHandler) (session.TurnRecord, error) {
		panic("unexpected worker")
	}, Delete: func(context.Context, string, string, string) error { panic("unexpected delete") }, RolePackages: func(_ context.Context, dir string) (session.RoleCatalog, error) {
		data, err := os.ReadFile(filepath.Join(dir, ".nekocode", "roles", "reader", "role.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "builtin/invalid") {
			return session.RoleCatalog{Errors: map[string]string{"project/reader": "invalid tool"}}, nil
		}
		return session.RoleCatalog{Roles: []session.RolePackage{{ID: "project/reader", Main: true}}}, nil
	}})
	handler := s.Handler()
	call := func(method, url string, body any, want int) []byte {
		t.Helper()
		data, _ := json.Marshal(body)
		req := httptest.NewRequest(method, url, bytes.NewReader(data))
		req.Header.Set("Authorization", "Bearer test")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: %d %s", method, url, rec.Code, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	path := "/api/role-packages/project/reader/manifest?workspace=" + w.ID
	var doc struct {
		Version string
		Fields  map[string]string
	}
	if err := json.Unmarshal(call("GET", path, nil, 200), &doc); err != nil || doc.Fields["instructions"] != "Read" {
		t.Fatal(doc, err)
	}
	call("PUT", path, map[string]any{"version": doc.Version, "fields": map[string]string{"tools": "[builtin/invalid]"}}, 400)
	patch := map[string]any{"version": doc.Version, "fields": map[string]string{"instructions": "Read again", "max_steps": "8"}}
	call("PUT", path, patch, 204)
	call("PUT", path, patch, 409)
	for _, base := range []string{home, w.Path} {
		filename := filepath.Join(base, ".nekocode", "roles", "reader", "role.yaml")
		data, err := os.ReadFile(filename)
		if err != nil {
			t.Fatal(err)
		}
		if base == home && string(data) != initial || base == w.Path && (!bytes.Contains(data, []byte("Read again")) || !bytes.Contains(data, []byte("# keep")) || !bytes.Contains(data, []byte("builtin/check"))) {
			t.Fatal(string(data))
		}
	}
	userURL := "/api/role-packages/user/reader/manifest"
	create := map[string]any{"fields": map[string]string{"instructions": "Review"}}
	call("POST", userURL, create, 409)
	var userDoc struct{ Version string }
	if err := json.Unmarshal(call("GET", userURL, nil, 200), &userDoc); err != nil {
		t.Fatal(err)
	}
	preset, err := reg.CreateRoleWithPolicy(ctx, "review", "", cards.RolePolicy{Package: "user/reader"})
	if err != nil {
		t.Fatal(err)
	}
	call("DELETE", userURL, userDoc, 409)
	if err := reg.DeleteRole(ctx, preset.ID); err != nil {
		t.Fatal(err)
	}
	call("DELETE", userURL, map[string]string{"version": "stale"}, 409)
	call("DELETE", userURL, userDoc, 204)
	call("GET", userURL, nil, 404)
	backup, err := filepath.Glob(filepath.Join(home, ".nekocode", "removed-roles", "*", "role.yaml"))
	if err != nil || len(backup) != 1 {
		t.Fatal(backup, err)
	}
	if content, err := os.ReadFile(backup[0]); err != nil || string(content) != initial {
		t.Fatal(err, string(content))
	}
	call("POST", userURL, create, 201)
	call("POST", userURL, create, 409)
	call("DELETE", path, doc, 400)
	call("GET", "/api/role-packages/project/reader/manifest", nil, 400)
	call("PUT", "/api/role-packages/builtin/coder/manifest", patch, 400)
	userFile := filepath.Join(home, ".nekocode", "roles", "reader", "role.yaml")
	if err := os.Rename(userFile, userFile+".bak"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(userFile+".bak", userFile); err != nil {
		t.Fatal(err)
	}
	call("GET", "/api/role-packages/user/reader/manifest", nil, 400)
}
