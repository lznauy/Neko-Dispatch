package obs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"unicode/utf8"

	"nekodispatch/cards"
	"nekodispatch/session"
)

type CardActions struct {
	Interrupt          func(context.Context, string, string, string) error
	RolePackages       func(context.Context, string) (session.RoleCatalog, error)
	SessionBindings    func() (map[string]string, error)
	CanBindWorkspace   func(context.Context, cards.Card, cards.Workspace) error
	BindWorkspace      func(context.Context, string, string, string) error
	WorkspacePath      func(cards.Card) (string, bool, error)
	DefaultWorkspace   func() (string, bool)
	Models             func(context.Context) (session.ModelCatalog, error)
	SetRole            func(context.Context, string, string, cards.AgentRole) error
	SetModel           func(context.Context, string, string, *string, *string) (cards.ConversationModel, error)
	BoundSession       func(string) (string, error)
	DeleteConversation func(context.Context, string, string, string) error
	NewConversation    func(context.Context, string, string, string, cards.AgentRole) (cards.Conversation, error)
	Ask                func(context.Context, string, string, string, []session.Attachment, session.PreviewHandler) (session.TurnRecord, error)
	Delete             func(context.Context, string, string, string) error
}

func (s *Server) SetCards(reg *cards.Registry, actions CardActions) {
	s.cards = reg
	s.actions = actions
}

func (s *Server) cardWrites() bool {
	return s.cardWriteHint() == ""
}

func (s *Server) cardWriteHint() string {
	if !s.managementAccess() || s.actions.Ask == nil || s.actions.Delete == nil {
		return "当前为只读模式。在配置文件中设置 dashboard.allow_writes 为 true，使用本机监听或配置 dashboard.token 后重启即可管理任务。"
	}
	if s.cards == nil || s.store == nil {
		return "任务存储暂不可用，请检查服务日志。"
	}
	return ""
}

func writeAllowed(w http.ResponseWriter, r *http.Request, enabled bool) bool {
	if !enabled {
		writeError(w, http.StatusForbidden, "后台写入未启用")
		return false
	}
	if err := http.NewCrossOriginProtection().Check(r); err != nil {
		writeError(w, http.StatusForbidden, "请从本面板操作")
		return false
	}
	return true
}

func readInput(w http.ResponseWriter, r *http.Request, value any, limit int64) bool {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "需要 application/json")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(value); err != nil || dec.Decode(new(any)) != io.EOF {
		writeError(w, http.StatusBadRequest, "请求格式错误或长度超限")
		return false
	}
	return true
}

func (s *Server) handleCreateCard(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r, s.cardWrites()) {
		return
	}
	var input struct {
		Title       string
		WorkspaceID string   `json:"workspaceId"`
		RoleID      string   `json:"roleId"`
		Tags        []string `json:"tags"`
	}
	if !readInput(w, r, &input, 16<<10) {
		return
	}
	title := strings.TrimSpace(input.Title)
	if title == "" || utf8.RuneCountInString(title) > 80 {
		writeError(w, 400, "任务名称需要 1 至 80 个字符")
		return
	}
	role, err := s.selectedTaskRole(r.Context(), input.RoleID, input.WorkspaceID, "")
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	c, err := s.cards.CreateTask(r.Context(), title, input.WorkspaceID, role, input.Tags...)
	if errors.Is(err, cards.ErrTags) || errors.Is(err, cards.ErrWorkspace) {
		writeError(w, 400, err.Error())
		return
	}
	if err != nil {
		writeError(w, 503, "任务创建失败")
		return
	}
	writeJSON(w, 201, c)
}

func (s *Server) handleSetRole(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r, s.cardWrites() && s.actions.SetRole != nil) {
		return
	}
	var in struct {
		CardID string
		RoleID *string
	}
	if !readInput(w, r, &in, 4096) {
		return
	}
	if in.CardID == "" || in.RoleID == nil {
		writeError(w, 400, "缺少任务或角色标识")
		return
	}
	key := r.PathValue("chatID")
	role, err := s.selectedTaskRole(r.Context(), *in.RoleID, "", key)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if err := s.actions.SetRole(r.Context(), key, in.CardID, role); err != nil {
		writeError(w, 409, err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"roleId": role.ID, "roleName": role.Name, "roleModel": role.Model})
}

func (s *Server) handleRenameCard(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r, s.cardWrites()) {
		return
	}
	var in struct {
		CardID string   `json:"cardId"`
		Title  *string  `json:"title"`
		Tags   []string `json:"tags"`
	}
	if !readInput(w, r, &in, 16<<10) {
		return
	}
	if in.CardID == "" {
		writeError(w, 400, "缺少任务标识")
		return
	}
	if in.Title == nil && in.Tags == nil {
		writeError(w, 400, "请提供任务名称或标签")
		return
	}
	var title string
	if in.Title != nil {
		title = strings.TrimSpace(*in.Title)
		if title == "" || utf8.RuneCountInString(title) > 80 {
			writeError(w, 400, "任务名称需要 1 至 80 个字符")
			return
		}
	}
	err := s.cards.Edit(r.Context(), r.PathValue("chatID"), in.CardID, title, in.Tags)
	if errors.Is(err, cards.ErrTags) {
		writeError(w, 400, err.Error())
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, 409, "任务已变更或正在删除，请刷新")
		return
	}
	if err != nil {
		writeError(w, 503, "任务保存失败")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDeleteCard(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r, s.cardWrites()) {
		return
	}
	var input struct {
		CardID    string `json:"cardId"`
		SessionID string `json:"sessionId"`
	}
	if !readInput(w, r, &input, 2048) {
		return
	}
	if input.CardID == "" {
		writeError(w, 400, "缺少任务标识")
		return
	}
	if err := s.actions.Delete(r.Context(), r.PathValue("chatID"), input.CardID, input.SessionID); err != nil {
		writeError(w, 409, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleCreateConversation(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r, s.cardWrites() && s.actions.NewConversation != nil) {
		return
	}
	var input struct {
		CardID string `json:"cardId"`
		RoleID string `json:"roleId"`
		Title  string `json:"title"`
	}
	if !readInput(w, r, &input, 2048) {
		return
	}
	title := strings.TrimSpace(input.Title)
	if title == "" || utf8.RuneCountInString(title) > 80 {
		writeError(w, 400, "对话名称需要 1 至 80 个字符")
		return
	}
	key := r.PathValue("chatID")
	role, err := s.selectedTaskRole(r.Context(), input.RoleID, "", key)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	conv, err := s.actions.NewConversation(r.Context(), key, input.CardID, title, role)
	if err != nil {
		writeError(w, 409, err.Error())
		return
	}
	writeJSON(w, 201, conv)
}

func (s *Server) handleRedelivery(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r, s.cardWrites()) {
		return
	}
	var in struct {
		CardID string `json:"cardId"`
	}
	if !readInput(w, r, &in, 2048) {
		return
	}
	c, err := s.cards.Lookup(r.Context(), r.PathValue("chatID"))
	if err != nil || c.ID != in.CardID || c.Deleting {
		writeError(w, 409, "任务已变更，请刷新")
		return
	}
	if c.Origin == "schedule" {
		e, err := s.cards.ExecutionResult(r.Context(), c.ID, r.PathValue("id"))
		if err != nil || e.Source != "schedule" {
			writeError(w, 404, "找不到该计划的执行记录")
			return
		}
		if err = s.cards.RetryDelivery(r.Context(), cards.ScheduleQueue, e.ID); err != nil {
			writeError(w, 409, "当前通知不能补发")
			return
		}
		writeJSON(w, 202, map[string]string{"delivery": "pending"})
		return
	}
	if c.Source != cards.External || s.external == nil || !s.external.Enabled(c) {
		writeError(w, 409, "来源不可用")
		return
	}
	e, err := s.cards.Execution(r.Context(), c.Instance, r.PathValue("id"))
	if err != nil || e.CardID != c.ID {
		writeError(w, 404, "找不到该任务的执行记录")
		return
	}
	if err = s.external.RetryDelivery(r.Context(), c.Instance, e.ID); err != nil {
		writeError(w, 409, "当前通知不能补发")
		return
	}
	writeJSON(w, 202, map[string]string{"delivery": "pending"})
}

func (s *Server) handleConversationChange(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r, s.cardWrites()) {
		return
	}
	var in struct {
		CardID    string  `json:"cardId"`
		Title     string  `json:"title"`
		SessionID *string `json:"sessionId"`
	}
	if !readInput(w, r, &in, 2048) {
		return
	}
	if in.CardID == "" {
		writeError(w, 400, "缺少任务标识")
		return
	}
	key := r.PathValue("chatID")
	var err error
	if r.Method == http.MethodPatch {
		title := strings.TrimSpace(in.Title)
		if title == "" || utf8.RuneCountInString(title) > 80 {
			writeError(w, 400, "对话名称需要 1 至 80 个字符")
			return
		}
		err = s.cards.RenameConversation(r.Context(), key, in.CardID, title)
	} else {
		if s.actions.DeleteConversation == nil {
			writeError(w, 403, "对话删除未启用")
			return
		}
		if in.SessionID == nil {
			writeError(w, 400, "缺少当前会话标识")
			return
		}
		err = s.actions.DeleteConversation(r.Context(), key, in.CardID, *in.SessionID)
	}
	if err != nil {
		writeError(w, 409, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
