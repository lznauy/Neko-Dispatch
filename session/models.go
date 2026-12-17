package session

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

type ModelOption struct {
	Name  string `json:"name"`
	Model string `json:"model"`
}
type ModelCatalog struct {
	Models []ModelOption `json:"models"`
	Active string        `json:"active"`
}

const modelTimeout = 8 * time.Second

func DiscoverModels(ctx context.Context, bin string) (ModelCatalog, error) {
	var catalog ModelCatalog
	if err := readCatalog(ctx, bin, "", "model", &catalog); err != nil {
		return catalog, err
	}
	if catalog.Active == "" || len(catalog.Models) == 0 {
		return catalog, errors.New("没有可选的已配置模型")
	}
	return catalog, nil
}

type controlResponse struct {
	Body  json.RawMessage
	Error string
}
type controlRejected string

func (e controlRejected) Error() string { return string(e) }

// Correlate management calls independently of best-effort observation polling.
func (s *Session) controlRequest(ctx context.Context, request map[string]string, result any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id := "control-" + uuid.NewString()
	reply := make(chan controlResponse, 1)
	s.controlMu.Lock()
	s.controlReplies[id] = reply
	s.controlMu.Unlock()
	defer func() { s.controlMu.Lock(); delete(s.controlReplies, id); s.controlMu.Unlock() }()
	if err := s.send(map[string]any{"type": "control_request", "request_id": id, "request": request}); err != nil {
		return err
	}
	select {
	case r := <-reply:
		if r.Error != "" {
			return controlRejected(r.Error)
		}
		if result == nil {
			return nil
		}
		return json.Unmarshal(r.Body, result)
	case <-ctx.Done():
		return ctx.Err()
	case <-s.ctxDone:
		return errors.New("控制连接已关闭")
	}
}

func (s *Session) setRuntimeModel(ctx context.Context, name string) error {
	var selected struct {
		Model string `json:"model"`
	}
	err := s.controlRequest(ctx, map[string]string{"subtype": "model.set", "model": name}, &selected)
	if err == nil && selected.Model == "" {
		err = errors.New("NekoCode 未确认模型")
	}
	if err != nil {
		// A lost acknowledgement leaves the peer's model unknown. Retire this
		// generation before accepting another input; its successor uses the DB.
		var rejected controlRejected
		if !errors.As(err, &rejected) {
			s.Close()
		}
		return err
	}
	// A successful control reply can precede the first user turn and init frame.
	s.stats.SetSession("", map[string]any{"model": selected.Model})
	return nil
}

// ChangeModel keeps the peer acknowledgement and the durable choice ordered
// with user frames. If persistence fails a replacement reloads the old choice.
func (s *Session) ChangeModel(ctx context.Context, target string, save func() error) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if st := s.stats.State(); st == StateRunning || st == StateWaiting {
		return errors.New("本轮结束且队列清空后可切换模型")
	}
	ctx, cancel := context.WithTimeout(ctx, modelTimeout)
	defer cancel()
	if err := s.awaitResume(ctx); err != nil {
		return err
	}
	if err := s.setRuntimeModel(ctx, target); err != nil {
		return err
	}
	if err := save(); err != nil {
		s.Close()
		return err
	}
	s.restoreModel = ""
	return nil
}
