package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

type RolePackage struct {
	ID           string `json:"id"`
	Description  string `json:"description"`
	Source       string `json:"source"`
	Main         bool   `json:"main"`
	Delegated    bool   `json:"delegated"`
	RequiredRole string `json:"required_role,omitempty"`
}

type RoleCatalog struct {
	Roles  []RolePackage     `json:"roles"`
	Errors map[string]string `json:"errors"`
}

func (c RoleCatalog) CanStart(id string) bool {
	for _, role := range c.Roles {
		if role.ID == id {
			return role.Main
		}
	}
	return false
}

type catalogOutput struct{ buf bytes.Buffer }

func (w *catalogOutput) Write(p []byte) (int, error) {
	if len(p) > 1<<20-w.buf.Len() {
		return 0, errors.New("目录输出超出 1 MiB")
	}
	return w.buf.Write(p)
}

// readCatalog runs an offline query without opening a session or inheriting daemon secrets.
func readCatalog(ctx context.Context, bin, project, kind string, dest any) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := headlessCommand(ctx, executable(bin), project, kind, "list", "--json")
	cmd.WaitDelay = time.Second
	var stdout catalogOutput
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return fmt.Errorf("请检查 NekoCode 配置及版本是否支持 %s list --json（退出码 %d）", kind, exit.ExitCode())
		}
		return fmt.Errorf("NekoCode %s list --json: %w", kind, err)
	}
	if err := json.Unmarshal(stdout.buf.Bytes(), dest); err != nil {
		return fmt.Errorf("NekoCode %s list --json: %w", kind, err)
	}
	return nil
}

func DiscoverRoles(ctx context.Context, bin, project string) (RoleCatalog, error) {
	if project == "" {
		dir, err := os.MkdirTemp("", "nekodispatch-roles-")
		if err != nil {
			return RoleCatalog{}, err
		}
		defer os.RemoveAll(dir)
		project = dir
	}
	var catalog RoleCatalog
	if err := readCatalog(ctx, bin, project, "role", &catalog); err != nil {
		return RoleCatalog{}, err
	}
	if catalog.Roles == nil || catalog.Errors == nil {
		return RoleCatalog{}, errors.New("NekoCode 角色目录缺少 roles 或 errors")
	}
	for _, r := range catalog.Roles {
		source, name, ok := strings.Cut(r.ID, "/")
		if !ok || name == "" || source != r.Source || !r.Main && !r.Delegated {
			return RoleCatalog{}, fmt.Errorf("无效的 NekoCode 角色目录记录 %q", r.ID)
		}
	}
	return catalog, nil
}
