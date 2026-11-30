// Package external adapts authenticated ticket events to the daemon's Agent
// submission entry point. Execution and result delivery have separate lifetimes.
package external

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"nekodispatch/cards"
	"nekodispatch/internal/execution"
)

type Source struct {
	PublicURL string `json:"public_url,omitempty"` // Advertised A2A interface URL.

	Webhook      bool       `json:"-"` // Carries the connection type even before its first rule exists.
	Disabled     bool       `json:"disabled,omitempty"`
	Rules        []HookRule `json:"rules,omitempty"`
	DefinitionID string     `json:"definition_id,omitempty"`
	// A webhook activation point selects an event and supplies its task instruction.
	EventType   string `json:"event_type,omitempty"`
	Instruction string `json:"instruction,omitempty"`

	ID            string   `json:"id,omitempty"`
	Token         string   `json:"token,omitempty"`
	CallbackURL   string   `json:"callback_url,omitempty"`
	CallbackToken string   `json:"callback_token,omitempty"`
	WorkspaceID   string   `json:"workspace_id,omitempty"`
	Workspace     string   `json:"workspace,omitempty"`
	ApproveTools  []string `json:"approve_tools,omitempty"`
}

var sourceID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func (s Source) Kind() string {
	if s.PublicURL != "" {
		return "a2a"
	}
	if s.IsWebhook() {
		return "webhook"
	}
	return "external"
}

func (s Source) Instance() string {
	if s.Kind() == "a2a" {
		return "$a2a/" + s.ID
	}
	return s.ID
}

func (s Source) Validate() error {
	if !sourceID.MatchString(s.ID) || strings.TrimSpace(s.Token) == "" || strings.TrimSpace(s.Token) != s.Token {
		return errors.New("external 需要有效的 id 和 token")
	}
	if s.PublicURL != "" {
		u, err := url.Parse(s.PublicURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery {
			return errors.New("A2A public_url 需要客户端可访问的 HTTP(S) 接口地址")
		}
	}
	if s.CallbackURL != "" {
		u, err := url.Parse(s.CallbackURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return errors.New("callback_url 需要固定 HTTP(S) 地址")
		}
	} else if s.CallbackToken != "" {
		return errors.New("callback_token 需要 callback_url")
	}
	return nil
}

type Runner = execution.Runner
type wakeups struct {
	deliver chan struct{}
}

type Service struct {
	mu       sync.RWMutex
	ctx      context.Context
	workers  sync.WaitGroup
	wake     map[string]wakeups
	queue    *execution.Queue
	registry *cards.Registry
	sources  map[string]Source
	run      Runner
	client   *http.Client
}

func New(reg *cards.Registry, sources map[string]Source, run Runner) *Service {
	wake := make(map[string]wakeups, len(sources))
	for id := range sources {
		wake[id] = wakeups{deliver: make(chan struct{}, 1)}
	}
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	copied := make(map[string]Source, len(sources))
	for id, src := range sources {
		copied[id] = src
	}
	return &Service{queue: execution.NewQueue(reg), registry: reg, sources: copied, run: run, client: client, wake: wake}
}

func (s *Service) Enabled(c cards.Card) bool {
	src, _, ok := s.source(strings.TrimPrefix(c.Instance, "$a2a/"))
	return ok && src.Instance() == c.Instance && src.Workspace == c.Workspace
}

// The database holds all pending work. A buffered signal only asks an idle
// worker to drain it, so concurrent submissions never block on a busy agent.
func signalWork(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (s *Service) RetryDelivery(ctx context.Context, instance, id string) error {
	if err := s.registry.RetryDelivery(ctx, instance, id); err != nil {
		return err
	}
	_, wake, _ := s.source(instance)
	signalWork(wake.deliver)
	return nil
}

func (s *Service) Start(ctx context.Context) func() {
	waitDelivery := s.StartWithQueue(ctx, s.queue)
	waitExecutions := s.queue.Start(ctx, execution.DefaultConcurrency)
	return func() { waitExecutions(); waitDelivery() }
}

func (s *Service) StartWithQueue(ctx context.Context, q *execution.Queue) func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queue = q
	s.ctx = ctx
	for _, src := range s.sources {
		s.startSource(src)
	}
	return s.workers.Wait
}

func (s *Service) source(id string) (Source, wakeups, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	src, ok := s.sources[id]
	return src, s.wake[id], ok
}

// Configure installs the adapter after persistence. Workers use a stable source
// ID; every inbound request reads the current credential and activation rule.
func (s *Service) Configure(src Source) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, exists := s.sources[src.ID]
	s.sources[src.ID] = src
	if !exists {
		s.wake[src.ID] = wakeups{deliver: make(chan struct{}, 1)}
		if s.ctx != nil && s.ctx.Err() == nil {
			s.startSource(src)
		}
	}
}
func (s *Service) startSource(src Source) {
	wake := s.wake[src.ID]
	s.queue.Register(src.Instance(), s.run, func(e cards.Execution) {
		if e.Callback != "" {
			signalWork(wake.deliver)
		}
	})
	if src.PublicURL != "" {
		return
	} // A2A callers retrieve results by task ID.
	s.workers.Go(func() { s.deliveryWorker(s.ctx, src.ID, wake.deliver) })
}

func (s *Service) deliveryWorker(ctx context.Context, id string, wake <-chan struct{}) {
	for ctx.Err() == nil {
		e, err := s.registry.ClaimExecution(ctx, id, true)
		if err == nil {
			src, _, _ := s.source(id)
			s.deliver(ctx, src, e)
			continue
		}
		var retry <-chan time.Time
		if !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
			log.Printf("external %s 读取队列失败: %v", id, err)
			retry = time.After(time.Second)
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-retry:
		}
	}
}

func (s *Service) deliver(ctx context.Context, src Source, e cards.Execution) {
	state, detail := "pending", ""
	if ctx.Err() == nil {
		state = "delivered"
		if err := s.postResult(ctx, src, e); err != nil {
			// Once the HTTP attempt starts the peer might already have
			// received the result, including when shutdown cancels the request.
			state, detail = "failed", err.Error()
		}
	}
	execution.SaveState(ctx, e.ID, func() error { return s.registry.CompleteDelivery(context.Background(), e.ID, state, detail) })
}

func (s *Service) postResult(ctx context.Context, src Source, e cards.Execution) error {
	if src.CallbackURL != e.Callback || e.Callback == "" {
		return errors.New("回调地址已变更，请核对原投递目标")
	}
	fields := map[string]string{"execution_id": e.ID, "event_id": e.Event, "card_id": e.CardID, "status": e.Status, "result": e.Result}
	if src.IsWebhook() {
		fields["subject"] = e.Ticket
	} else {
		fields["ticket_id"] = e.Ticket
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.Callback, bytes.NewReader(payload))
	if err != nil {
		return errors.New("无法创建回调请求")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", e.ID)
	if src.CallbackToken != "" {
		req.Header.Set("Authorization", "Bearer "+src.CallbackToken)
	}
	res, err := s.client.Do(req)
	if err != nil {
		return errors.New("回调连接失败或超时")
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("回调服务返回 HTTP %d", res.StatusCode)
	}
	return nil
}
