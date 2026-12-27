package session

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

type ModelOption struct {
	Name               string   `json:"name"`
	Model              string   `json:"model"`
	ReasoningEffort    string   `json:"reasoning_effort,omitempty"`
	ReasoningEfforts   []string `json:"reasoning_efforts,omitempty"`
	ReasoningSource    string   `json:"reasoning_source,omitempty"`
	ReasoningReference string   `json:"reasoning_reference,omitempty"`
}
type ModelCatalog struct {
	Models []ModelOption `json:"models"`
	Active string        `json:"active"`
}

var validReasoningEfforts = []string{"auto", "none", "minimal", "low", "medium", "high", "xhigh", "max"}

// NormalizeReasoningEffort validates a conversation reasoning effort preference.
// Empty string means "follow the model's configured default"; "auto" explicitly
// overrides a non-empty model default to provider automatic.
func NormalizeReasoningEffort(value string) (string, bool) {
	if strings.TrimSpace(value) != value {
		return "", false
	}
	if value == "" {
		return "", true
	}
	effort := strings.ToLower(value)
	return effort, slices.Contains(validReasoningEfforts, effort)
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
func (s *Session) controlRequest(ctx context.Context, method string, params any, result any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id := "control-" + uuid.NewString()
	reply := make(chan controlResponse, 1)
	s.controlMu.Lock()
	s.controlReplies[id] = reply
	s.controlMu.Unlock()
	defer func() { s.controlMu.Lock(); delete(s.controlReplies, id); s.controlMu.Unlock() }()
	envelope := map[string]any{"type": "control_request", "request_id": id, "method": method}
	if params != nil {
		envelope["params"] = params
	}
	if err := s.send(envelope); err != nil {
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

func (s *Session) setRuntimeSelection(ctx context.Context, model, effort *string) error {
	params := map[string]any{}
	if model != nil {
		params["model"] = *model
	}
	if effort != nil {
		params["reasoning_effort"] = *effort
	}
	var selected ModelSelection
	err := s.controlRequest(ctx, "model.set", params, &selected)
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
	s.stats.SetSession("", map[string]any{"model": selected.Model, "reasoning_effort": selected.ReasoningEffort})
	return nil
}

// ChangeModel keeps the peer acknowledgement and the durable choice ordered
// with user frames. If persistence fails a replacement reloads the old choice.
func (s *Session) ChangeModel(ctx context.Context, target string, save func() error) error {
	return s.ChangeModelSelection(ctx, &target, nil, save)
}

// ChangeModelSelection updates the session's model and/or reasoning effort atomically.
func (s *Session) ChangeModelSelection(ctx context.Context, model, effort *string, save func() error) error {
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
	if err := s.ensureInitializedLocked(ctx); err != nil {
		return err
	}
	// If this worker has not replayed its saved model preference yet and only
	// reasoning effort is being updated, apply both together so the effort
	// attaches to the conversation's model rather than NekoCode's active default.
	if model == nil && s.restoreModel != "" {
		m := s.restoreModel
		model = &m
	}
	if err := s.setRuntimeSelection(ctx, model, effort); err != nil {
		return err
	}
	if err := save(); err != nil {
		s.Close()
		return err
	}
	s.restoreModel = ""
	s.restoreEffort = ""
	return nil
}
