package external

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/uuid"
	"nekodispatch/cards"
)

// One well-known Agent Card identifies the configured A2A channel. The
// interface URL is deployment configuration and never derived from Host.
func (s *Service) mountA2A(mux *http.ServeMux) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for id, src := range s.sources {
		if src.PublicURL == "" {
			continue
		}
		mux.HandleFunc("GET /.well-known/agent-card.json", func(w http.ResponseWriter, r *http.Request) {
			current, _, ok := s.source(id)
			if !ok || current.Disabled {
				http.NotFound(w, r)
				return
			}
			jsonReply(w, 200, agentCard(current))
		})
		mux.HandleFunc("POST /a2a/message:send", s.authorizeA2A(id, s.sendA2A))
		mux.HandleFunc("POST /a2a/tasks/{action}", s.authorizeA2A(id, s.cancelA2A))
		mux.HandleFunc("GET /a2a/tasks/{id}", s.authorizeA2A(id, s.getA2A))
		return
	}
}

func (s *Service) getA2A(w http.ResponseWriter, r *http.Request, src Source) {
	e, err := s.registry.Execution(r.Context(), src.Instance(), r.PathValue("id"))
	if err != nil || e.Status == "deleted" {
		a2aLookupError(w, err)
		return
	}
	writeA2A(w, 200, executionTask(e))
}

func (s *Service) cancelA2A(w http.ResponseWriter, r *http.Request, src Source) {
	id, ok := strings.CutSuffix(r.PathValue("action"), ":cancel")
	if !ok {
		a2aError(w, 501, "UNIMPLEMENTED", "此任务操作不可用")
		return
	}
	e, err := s.registry.CancelQueuedExecution(r.Context(), src.Instance(), id)
	if errors.Is(err, cards.ErrConflict) {
		a2aError(w, 400, "FAILED_PRECONDITION", "仅排队中的任务可撤销")
		return
	}
	if err != nil || e.Status == "deleted" {
		a2aLookupError(w, err)
		return
	}
	writeA2A(w, 200, executionTask(e))
}

func (s *Service) authorizeA2A(id string, next func(http.ResponseWriter, *http.Request, Source)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		current, _, _ := s.source(id)
		method, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !strings.EqualFold(method, "Bearer") || subtle.ConstantTimeCompare([]byte(token), []byte(current.Token)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="a2a"`)
			a2aError(w, 401, "UNAUTHENTICATED", "A2A 来源凭证无效")
			return
		}
		if current.Disabled {
			a2aError(w, 409, "FAILED_PRECONDITION", "A2A 来源已停用")
			return
		}
		if version := r.Header.Get("A2A-Version"); version != "" && version != "1.0" {
			a2aError(w, 400, "INVALID_ARGUMENT", "需要 A2A 1.0")
			return
		}
		next(w, r, current)
	}
}

func agentCard(src Source) *a2a.AgentCard {
	return &a2a.AgentCard{
		Name: src.ID, Description: "通过 NekoDispatch 执行文本任务", Version: "1",
		SupportedInterfaces: []*a2a.AgentInterface{a2a.NewAgentInterface(src.PublicURL, a2a.TransportProtocolHTTPJSON)},
		DefaultInputModes:   []string{"text/plain"}, DefaultOutputModes: []string{"text/plain"},
		Skills:               []a2a.AgentSkill{{ID: "dispatch", Name: "执行任务", Description: "在配置的工作区运行文本任务并返回结果", Tags: []string{"task"}}},
		SecuritySchemes:      a2a.NamedSecuritySchemes{"bearer": a2a.HTTPAuthSecurityScheme{Scheme: "Bearer"}},
		SecurityRequirements: a2a.SecurityRequirementsOptions{{"bearer": a2a.SecuritySchemeScopes{}}},
	}
}

func writeA2A(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/a2a+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func a2aError(w http.ResponseWriter, code int, status, msg string) {
	writeA2A(w, code, map[string]any{"error": map[string]any{"code": code, "status": status, "message": msg}})
}

func a2aLookupError(w http.ResponseWriter, err error) {
	if err == nil || errors.Is(err, sql.ErrNoRows) {
		a2aError(w, 404, "NOT_FOUND", "任务不存在")
		return
	}
	a2aError(w, 503, "UNAVAILABLE", "读取任务失败")
}

func executionTask(e cards.Execution) *a2a.Task {
	t := &a2a.Task{ID: a2a.TaskID(e.ID), ContextID: e.Ticket}
	switch e.Status {
	case "queued":
		t.Status.State = a2a.TaskStateSubmitted
	case "running":
		t.Status.State = a2a.TaskStateWorking
	case "canceled":
		t.Status.State = a2a.TaskStateCanceled
	case "completed":
		t.Status.State = a2a.TaskStateCompleted
		t.Artifacts = []*a2a.Artifact{{ID: a2a.ArtifactID(e.ID), Parts: a2a.ContentParts{a2a.NewTextPart(e.Result)}}}
	default:
		t.Status.State = a2a.TaskStateFailed
		t.Status.Message = &a2a.Message{ID: e.ID, Role: a2a.MessageRoleAgent, TaskID: t.ID, ContextID: t.ContextID, Parts: a2a.ContentParts{a2a.NewTextPart(e.Result)}}
	}
	return t
}

func (s *Service) sendA2A(w http.ResponseWriter, r *http.Request, src Source) {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" && media != "application/a2a+json" {
		a2aError(w, 415, "INVALID_ARGUMENT", "需要 A2A JSON 请求")
		return
	}
	var req a2a.SendMessageRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := dec.Decode(&req); err != nil || dec.Decode(new(any)) != io.EOF || req.Message == nil {
		a2aError(w, 400, "INVALID_ARGUMENT", "需要完整的 A2A 消息")
		return
	}
	msg := req.Message
	if !validKey(msg.ID) || msg.Role != a2a.MessageRoleUser || msg.TaskID != "" || (msg.ContextID != "" && !validKey(msg.ContextID)) {
		a2aError(w, 400, "INVALID_ARGUMENT", "请使用新的用户消息或通过 contextId 续聊")
		return
	}
	var parts []string
	for _, part := range msg.Parts {
		if part == nil {
			a2aError(w, 400, "INVALID_ARGUMENT", "消息包含空 Part")
			return
		}
		value, ok := part.Content.(a2a.Text)
		if !ok {
			a2aError(w, 400, "INVALID_ARGUMENT", "仅支持文本 Part")
			return
		}
		parts = append(parts, string(value))
	}
	prompt := strings.Join(parts, "\n")
	if strings.TrimSpace(prompt) == "" {
		a2aError(w, 400, "INVALID_ARGUMENT", "文本不能为空")
		return
	}
	if cfg := req.Config; cfg != nil && (cfg.PushConfig != nil || len(cfg.AcceptedOutputModes) > 0 && !slices.Contains(cfg.AcceptedOutputModes, "text/plain")) {
		a2aError(w, 400, "INVALID_ARGUMENT", "此 Agent 支持轮询和 text/plain 输出")
		return
	}
	conversation := msg.ContextID
	if conversation == "" {
		// Replaying an initial send after a lost response must return the same task.
		conversation = uuid.NewSHA1(uuid.NameSpaceURL, []byte(src.Instance()+"\x00"+msg.ID)).String()
	}
	e, created, err := s.accept(src, func(current Source) (cards.Execution, bool, error) {
		return s.registry.AcceptA2A(r.Context(), current.Instance(), msg.ID, conversation, prompt, current.Workspace, current.WorkspaceID, current.DefinitionID)
	})
	if err != nil {
		code, detail := executionFailure(err)
		status := map[int]string{401: "UNAUTHENTICATED", 404: "NOT_FOUND", 409: "FAILED_PRECONDITION", 410: "NOT_FOUND", 503: "UNAVAILABLE"}[code]
		a2aError(w, code, status, detail)
		return
	}
	if created {
		s.queue.Wake()
	}
	if req.Config == nil || !req.Config.ReturnImmediately {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for e.Status == "queued" || e.Status == "running" {
			select {
			case <-r.Context().Done():
				return
			case <-ticker.C:
				e, err = s.registry.Execution(r.Context(), src.Instance(), e.ID)
				if err != nil || e.Status == "deleted" {
					a2aLookupError(w, err)
					return
				}
			}
		}
	}
	writeA2A(w, 200, map[string]*a2a.Task{"task": executionTask(e)})
}
