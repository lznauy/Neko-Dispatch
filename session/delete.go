package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

func executable(bin string) string {
	if bin != "" {
		return bin
	}
	if _, err := exec.LookPath("nekocode-headless"); err == nil {
		return "nekocode-headless"
	}
	return "nekocode-tui"
}

// A headless worker needs its model and workspace environment. The WeCom
// bot credential and the dashboard administrator token belong to the daemon.
func headlessCommand(ctx context.Context, bin, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = slices.DeleteFunc(cmd.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return strings.EqualFold(name, "WECOM_BOT_SECRET") || strings.EqualFold(name, "WECOM_OBS_TOKEN") || strings.EqualFold(name, "NEKODISPATCH_OBS_TOKEN")
	})
	return cmd
}

// DeleteSaved uses a separate, unbound headless connection. NekoCode cleans
// session recordings, image attachments and checkpoints via its native API.
func DeleteSaved(ctx context.Context, opts Options, id string) error {
	if id == "" || CheckSnapshot("", id) == SnapshotInvalidID {
		return errors.New("无效的 session ID")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req := map[string]any{"type": "control_request", "request_id": "delete", "method": "session.delete", "params": map[string]string{"session_id": id}}
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	// Session storage is addressed by ID. A cleanup process must also work
	// after the project is moved, and needs no project-local configuration.
	dir, err := os.MkdirTemp("", "nekodispatch-delete-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	cmd := headlessCommand(ctx, executable(opts.Bin), dir, "--headless")
	cmd.Stdin = bytes.NewReader(append(data, '\n'))
	cmd.Stderr = opts.Stderr
	cmd.WaitDelay = time.Second
	data, err = cmd.Output()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// A zero exit status alone also occurs with peers which ignore controls.
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		var frame struct {
			Type      string `json:"type"`
			RequestID string `json:"request_id"`
			OK        bool   `json:"ok"`
			Error     string `json:"error"`
			Result    struct {
				Deleted string `json:"deleted"`
			} `json:"result"`
		}
		if json.Unmarshal(line, &frame) != nil || frame.Type != "control_response" || frame.RequestID != "delete" {
			continue
		}
		if frame.OK && frame.Result.Deleted == id {
			return nil
		}
		return fmt.Errorf("NekoCode 拒绝删除 session: %s", frame.Error)
	}
	if err != nil {
		return fmt.Errorf("启动 session 删除操作: %w", err)
	}
	return errors.New("NekoCode 未确认删除 session，请检查版本后重试")
}
