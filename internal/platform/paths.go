// Package platform resolves deployment settings shared by the daemon and router.
package platform

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Env reads a platform setting, including an explicitly empty override.
func Env(name string) string {
	if v, ok := os.LookupEnv("NEKODISPATCH_" + name); ok {
		return v
	}
	return os.Getenv("WECOM_" + name)
}

func DataDir() string {
	home, _ := os.UserHomeDir()
	if dir := strings.TrimSpace(Env("DATA_DIR")); dir != "" {
		if filepath.IsAbs(dir) {
			return dir
		}
		return filepath.Join(home, dir)
	}
	// Keep using one complete installation, including its lock and session map.
	legacy := filepath.Join(home, ".wecom-bot")
	if _, err := os.Stat(legacy); !errors.Is(err, os.ErrNotExist) {
		return legacy
	}
	return filepath.Join(home, ".nekodispatch")
}
