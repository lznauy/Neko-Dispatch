package external

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"unicode/utf8"

	"nekodispatch/cards"
)

func jsonReply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, status int, msg string) {
	jsonReply(w, status, map[string]string{"error": msg})
}

func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/external/{source}/executions", s.authorize(s.submit))
	mux.HandleFunc("GET /api/external/{source}/executions/{id}", s.authorize(s.lookup))
	mux.HandleFunc("POST /api/external/{source}/executions/{id}/redeliver", s.authorize(s.retry))
	mux.HandleFunc("POST /api/hooks/{source}", s.authorize(s.activate))
	mux.HandleFunc("GET /api/hooks/{source}/executions/{id}", s.authorize(s.hookStatus))
	s.mountA2A(mux)
	return mux
}
func (s *Service) authorize(next func(http.ResponseWriter, *http.Request, Source)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		src, _, ok := s.source(r.PathValue("source"))
		method, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || src.PublicURL != "" || (strings.HasPrefix(r.URL.Path, "/api/hooks/") != src.IsWebhook()) || !strings.EqualFold(method, "Bearer") || subtle.ConstantTimeCompare([]byte(token), []byte(src.Token)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="external"`)
			fail(w, 401, "来源凭证无效")
			return
		}
		next(w, r, src)
	}
}

var (
	errSourceDisabled   = errors.New("激活源已停用")
	errSourceCredential = errors.New("来源凭证已变更")
)

// Check the current switch and credential again after reading the request body.
// Configure waits for a database admission, never for a slow HTTP client.
func (s *Service) accept(src Source, enqueue func(Source) (cards.Execution, bool, error)) (cards.Execution, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	current := s.sources[src.ID]
	if subtle.ConstantTimeCompare([]byte(current.Token), []byte(src.Token)) != 1 {
		return cards.Execution{}, false, errSourceCredential
	}
	if current.Disabled {
		return cards.Execution{}, false, errSourceDisabled
	}
	return enqueue(current)
}

func (s *Service) submit(w http.ResponseWriter, r *http.Request, src Source) {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" {
		fail(w, 415, "需要 application/json")
		return
	}
	var in struct {
		Event  string `json:"event_id"`
		Ticket string `json:"ticket_id"`
		Text   string `json:"text"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || dec.Decode(new(any)) != io.EOF || strings.TrimSpace(in.Text) == "" || !validKey(in.Ticket) || !validKey(in.Event) {
		fail(w, 400, "需要有效的 ticket_id、event_id 和 text")
		return
	}
	e, created, err := s.accept(src, func(src Source) (cards.Execution, bool, error) {
		return s.registry.AcceptTicket(r.Context(), src.ID, in.Event, in.Ticket, in.Text, src.CallbackURL, src.Workspace)
	})
	if err != nil {
		executionError(w, err)
		return
	}
	code := http.StatusOK
	if created {
		code = http.StatusAccepted
		s.queue.Wake()
	}
	w.Header().Set("Location", "/api/external/"+src.ID+"/executions/"+e.ID)
	jsonReply(w, code, e)
}
func validKey(s string) bool {
	return s != "" && strings.TrimSpace(s) == s && utf8.RuneCountInString(s) <= 160
}

func executionError(w http.ResponseWriter, err error) {
	code, msg := executionFailure(err)
	fail(w, code, msg)
}

func executionFailure(err error) (int, string) {
	var admission *cards.AdmissionError
	if errors.As(err, &admission) {
		switch admission.Outcome {
		case "template_missing":
			return http.StatusConflict, "触发源绑定的任务模板不存在，请更新来源配置"
		case "workspace_missing":
			return http.StatusConflict, "触发源绑定的工作区不存在，请更新来源配置"
		case "workspace_unavailable":
			return http.StatusConflict, admission.Error()
		}
	}
	switch {
	case errors.Is(err, errSourceCredential):
		return 401, err.Error()
	case errors.Is(err, errSourceDisabled), errors.Is(err, cards.ErrConflict):
		return 409, err.Error()
	case errors.Is(err, cards.ErrDeleted):
		return 410, err.Error()
	case errors.Is(err, sql.ErrNoRows):
		return 404, "执行记录不存在"
	default:
		return 503, "执行存储暂不可用"
	}
}
func (s *Service) lookup(w http.ResponseWriter, r *http.Request, src Source) {
	e, err := s.registry.Execution(r.Context(), src.ID, r.PathValue("id"))
	if err != nil {
		executionError(w, err)
		return
	}
	if e.Status == "deleted" {
		executionError(w, cards.ErrDeleted)
		return
	}
	jsonReply(w, 200, e)
}
func (s *Service) retry(w http.ResponseWriter, r *http.Request, src Source) {
	if err := s.RetryDelivery(r.Context(), src.ID, r.PathValue("id")); err != nil {
		executionError(w, err)
		return
	}
	jsonReply(w, 202, map[string]string{"delivery": "pending"})
}
