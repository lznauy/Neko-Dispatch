package external

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"nekodispatch/cards"
)

// Each event type selects one activation rule within an authenticated source.
type HookRule struct {
	EventType    string `json:"event_type"`
	DefinitionID string `json:"definition_id,omitempty"`
	Instruction  string `json:"instruction,omitempty"`
	Conversation string `json:"conversation,omitempty"`
}

func (s Source) IsWebhook() bool { return s.Webhook || s.EventType != "" || s.Rules != nil }

func (s Source) HookRules() []HookRule {
	if s.Rules != nil {
		return s.Rules
	}
	if s.EventType == "" && s.Instruction == "" && s.DefinitionID == "" {
		return nil
	}
	return []HookRule{{EventType: s.EventType, DefinitionID: s.DefinitionID, Instruction: s.Instruction}}
}

func (s Source) ValidateWebhook() error {
	if s.Rules != nil && (s.EventType != "" || s.Instruction != "" || s.DefinitionID != "") {
		return errors.New("rules 与旧版单规则字段不能同时设置")
	}
	rules := s.HookRules()

	seen := map[string]bool{}
	for _, rule := range rules {
		if !validKey(rule.EventType) || (rule.DefinitionID == "") == (strings.TrimSpace(rule.Instruction) == "") || utf8.RuneCountInString(rule.Instruction) > 16000 {
			return errors.New("每条规则需要事件类型，并选择一个模板或填写 1 至 16000 字的指令")
		}
		if seen[rule.EventType] {
			return errors.New("同一连接的事件类型不能重复")
		}
		seen[rule.EventType] = true
		if rule.Conversation != "" && rule.Conversation != "continue" && rule.Conversation != "new" {
			return errors.New("无效的对话策略")
		}
	}
	return s.Validate()
}

type HookEvent struct {
	ID      string          `json:"event_id"`
	Type    string          `json:"event_type"`
	Subject string          `json:"subject"`
	Data    json.RawMessage `json:"data"`
}

const HookBodyLimit = 128 << 10

var ErrHookSample = errors.New("需要有效的 event_id、event_type、subject 和 data，且只能包含一条事件")

type hookSample struct {
	HookEvent
	identity string
}

func decodeHook(reader io.Reader) (hookSample, error) {
	var event HookEvent
	dec := json.NewDecoder(reader)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&event); err != nil || dec.Decode(new(any)) != io.EOF || !validKey(event.ID) || !validKey(event.Type) || !validKey(event.Subject) || len(event.Data) == 0 {
		return hookSample{}, ErrHookSample
	}
	var data any
	payload := json.NewDecoder(bytes.NewReader(event.Data))
	payload.UseNumber()
	if err := payload.Decode(&data); err != nil {
		return hookSample{}, ErrHookSample
	}
	event.Data, _ = json.Marshal(data)
	body, _ := json.Marshal(event)
	return hookSample{HookEvent: event, identity: string(body)}, nil
}

func (src Source) routeHook(eventType string) (cards.WebhookRoute, string) {
	route := cards.WebhookRoute{EventType: eventType, WorkspaceID: src.WorkspaceID}
	for _, rule := range src.HookRules() {
		if rule.EventType == eventType {
			route.Matched = true
			route.DefinitionID = rule.DefinitionID
			route.NewConversation = rule.Conversation == "new"
			return route, rule.Instruction
		}
	}
	return route, ""
}

func (s *Service) PreviewHook(ctx context.Context, id string, reader io.Reader) (cards.WebhookPlan, error) {
	sample, err := decodeHook(reader)
	if err != nil {
		return cards.WebhookPlan{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	src, ok := s.sources[id]
	if !ok || !src.IsWebhook() {
		return cards.WebhookPlan{}, sql.ErrNoRows
	}
	if src.Disabled {
		return cards.WebhookPlan{Outcome: "disabled", EventType: sample.Type}, nil
	}
	rule, instruction := src.routeHook(sample.Type)
	plan, err := s.registry.PreviewWebhook(ctx, id, sample.ID, sample.Subject, sample.identity, src.Workspace, rule)
	plan.EventType = sample.Type
	if plan.Outcome == "accepted" && rule.DefinitionID == "" {
		plan.Instruction = instruction
	}
	if plan.Outcome == "unmatched" {
		for _, r := range src.HookRules() {
			plan.Expected = append(plan.Expected, r.EventType)
		}
	}
	return plan, err
}
func (s *Service) HookReceipts(ctx context.Context, id string) ([]cards.WebhookReceipt, error) {
	src, _, ok := s.source(id)
	if !ok || !src.IsWebhook() {
		return nil, sql.ErrNoRows
	}
	return s.registry.RecentWebhooks(ctx, id)
}

func (s *Service) activate(w http.ResponseWriter, r *http.Request, src Source) {
	receipt := cards.WebhookReceipt{At: time.Now().UnixMilli()}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
		defer cancel()
		if err := s.registry.RecordWebhook(ctx, src.ID, receipt); err != nil {
			log.Printf("保存 Webhook 接收记录失败: %v", err)
		}
	}()
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" {
		receipt.Outcome, receipt.Code = "invalid", 415
		fail(w, 415, "需要 application/json")
		return
	}
	sample, err := decodeHook(http.MaxBytesReader(w, r.Body, HookBodyLimit))
	if err != nil {
		receipt.Outcome, receipt.Code = "invalid", 400
		fail(w, 400, err.Error())
		return
	}
	receipt.Event, receipt.Kind, receipt.Subject = sample.ID, sample.Type, sample.Subject
	e, created, err := s.accept(src, func(current Source) (cards.Execution, bool, error) {
		route, instruction := current.routeHook(sample.Type)
		prompt := instruction + "\n\n事件数据（JSON）\n" + sample.identity
		return s.registry.RouteWebhook(r.Context(), current.ID, sample.ID, sample.Subject, prompt, sample.identity, current.CallbackURL, current.Workspace, route)
	})
	if errors.Is(err, cards.ErrUnmatchedEvent) {
		receipt.Outcome, receipt.Code = "unmatched", 204
		w.WriteHeader(204)
		return
	}
	if err != nil {
		var admission *cards.AdmissionError
		switch {
		case errors.As(err, &admission):
			receipt.Outcome = admission.Outcome
		case errors.Is(err, errSourceDisabled):
			receipt.Outcome = "disabled"
		case errors.Is(err, errSourceCredential):
			receipt.Outcome = "credential_changed"
		default:
			receipt.Outcome = "error"
		}
		code, msg := executionFailure(err)
		receipt.Code = code
		fail(w, code, msg)
		return
	}
	receipt.Outcome, receipt.Code, receipt.ExecutionID = "duplicate", 200, e.ID
	if created {
		receipt.Outcome, receipt.Code = "accepted", 202
		s.queue.Wake()
	}
	w.Header().Set("Location", "/api/hooks/"+src.ID+"/executions/"+e.ID)
	receipt.Code = s.hookReply(w, r, receipt.Code, e)
}

func (s *Service) hookStatus(w http.ResponseWriter, r *http.Request, src Source) {
	e, err := s.registry.Execution(r.Context(), src.ID, r.PathValue("id"))
	if err != nil {
		executionError(w, err)
		return
	}
	if e.Status == "deleted" {
		executionError(w, cards.ErrDeleted)
		return
	}
	s.hookReply(w, r, 200, e)
}
func (s *Service) hookReply(w http.ResponseWriter, r *http.Request, code int, e cards.Execution) int {
	c, err := s.registry.Lookup(r.Context(), e.Key)
	if err != nil {
		status, msg := executionFailure(err)
		fail(w, status, msg)
		return status
	}
	jsonReply(w, code, map[string]string{"execution_id": e.ID, "event_id": e.Event, "subject": e.Ticket, "card_id": e.CardID, "card_key": c.Key, "conversation_key": e.Key, "status": e.Status, "result": e.Result, "delivery": e.Delivery})
	return code
}
