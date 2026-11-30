package session

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDiscoverRolesUsesDeclaredEntries(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "headless")
	for _, tc := range []struct {
		output string
		valid  bool
	}{
		{`{"roles":[{"id":"builtin/worker","source":"builtin","main":false,"delegated":true,"required_role":"coordinator"},{"id":"project/worker","source":"project","main":true,"delegated":true}],"errors":{"user":"unreadable"}}`, true},
		{"Roles: 1 total", false}, {`{}`, false}, {`{"roles":[{"id":"bad"}],"errors":{}}`, false},
	} {
		body := "#!/bin/sh\n[ \"$*\" = 'role list --json' ] || exit 1\ncat <<'END'\n" + tc.output + "\nEND\n"
		if err := os.WriteFile(bin, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		c, err := DiscoverRoles(t.Context(), bin, t.TempDir())
		if (err == nil) != tc.valid || tc.valid && (!c.CanStart("project/worker") || c.CanStart("builtin/worker") || len(c.Roles) != 2 || c.Errors["user"] != "unreadable") {
			t.Fatalf("%+v, %v", c, err)
		}
	}
}
