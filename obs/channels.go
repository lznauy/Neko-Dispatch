package obs

import (
	"context"
	"errors"
	"nekodispatch/external"
	"net/http"
	"strings"
)

// ChannelInfo is the dashboard projection. Credentials never enter it.
type ChannelInfo struct {
	PublicURL      string              `json:"publicUrl,omitempty"`
	RuleVersion    string              `json:"ruleVersion,omitempty"`
	WorkspaceID    string              `json:"workspaceId,omitempty"`
	MessageScope   string              `json:"messageScope,omitempty"`
	GroupNameIssue string              `json:"groupNameIssue,omitempty"`
	Rules          []external.HookRule `json:"rules,omitempty"`
	DefinitionID   string              `json:"definitionId,omitempty"`
	EventType      string              `json:"eventType,omitempty"`
	Instruction    string              `json:"instruction,omitempty"`
	Type           string              `json:"type"`
	ID             string              `json:"id"`
	Names          []string            `json:"names,omitempty"`
	Enabled        bool                `json:"enabled"`
	Status         string              `json:"status"`
}
type ChannelInput struct {
	Section      string              `json:"section,omitempty"`
	RuleVersion  string              `json:"ruleVersion,omitempty"`
	WorkspaceID  *string             `json:"workspaceId,omitempty"`
	MessageScope string              `json:"messageScope,omitempty"`
	SetTemplate  bool                `json:"setTemplate,omitempty"`
	Rules        []external.HookRule `json:"rules,omitempty"`
	DefinitionID string              `json:"definitionId,omitempty"`
	EventType    string              `json:"eventType"`
	Instruction  string              `json:"instruction"`
	Type         string              `json:"type"`
	ID           string              `json:"id"`
	Names        []string            `json:"names"`
	Secret       string              `json:"secret"`
	Enabled      bool                `json:"enabled"`
}
type ChannelManager interface {
	Channels() []ChannelInfo
	SetChannelEnabled(context.Context, string, string, bool) error
	SaveChannel(context.Context, ChannelInput, bool) error
}

var ErrChannelInput = errors.New("无效的连接配置")
var ErrChannelConflict = errors.New("渠道配置已变更，请刷新后重试")

func (s *Server) SetChannels(manager ChannelManager, writable bool) {
	s.channelManager = manager
	s.channelWrites = writable
}
func (s *Server) listChannels(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	channels := []ChannelInfo{}
	if s.channelManager != nil {
		channels = s.channelManager.Channels()
		if !s.managementAccess() {
			for i := range channels {
				channels[i].Instruction = ""
				channels[i].Rules = nil
			}
		}
	}
	writeJSON(w, 200, map[string]any{"channels": channels, "writable": s.channelManager != nil && s.channelWrites && s.managementAccess()})
}
func (s *Server) saveChannel(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r, s.channelManager != nil && s.channelWrites && s.managementAccess()) {
		return
	}
	var in ChannelInput
	if !readInput(w, r, &in, 128<<10) {
		return
	}
	in.ID = strings.TrimSpace(in.ID)
	create := r.Method == http.MethodPost
	if (in.Type != "wecom" && in.Type != "webhook") || in.ID == "" || in.ID == "." || in.ID == ".." || len(in.ID) > 256 || strings.ContainsAny(in.ID, "/\\\x00\r\n") || (create && strings.TrimSpace(in.Secret) == "") || (in.Secret != "" && strings.TrimSpace(in.Secret) != in.Secret) {
		writeError(w, 400, "请填写有效的实例 ID 和凭证")
		return
	}
	if in.Type != "webhook" && in.Rules != nil {
		writeError(w, 400, "仅 Webhook 支持事件规则")
		return
	}
	if in.Section != "" && in.Section != "connection" && in.Section != "rules" || create && in.Section == "rules" {
		writeError(w, 400, "无效的配置操作")
		return
	}
	if !create && (in.Type != r.PathValue("kind") || in.ID != r.PathValue("id")) {
		writeError(w, 400, "编辑时渠道类型和 ID 必须一致")
		return
	}
	if err := s.channelManager.SaveChannel(r.Context(), in, create); err != nil {
		code := http.StatusConflict
		if errors.Is(err, ErrChannelInput) {
			code = http.StatusBadRequest
		} else if !errors.Is(err, ErrChannelConflict) {
			code = http.StatusServiceUnavailable
		}
		writeError(w, code, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Track only enabled instances in the aggregate health indicator.
func (c *Conn) EnableBot(id string, enabled bool) {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	delete(c.botErrors, id)
	if enabled {
		c.bots[id] = false
	} else {
		delete(c.bots, id)
	}
	c.Disabled = len(c.bots) == 0
	all := !c.Disabled
	for _, up := range c.bots {
		all = all && up
	}
	c.update(all, nil)
	if c.Disabled {
		c.LastError = ""
	}
}

func (c *Conn) BotStatus(id string) string {
	c.Mu.RLock()
	defer c.Mu.RUnlock()
	if c.bots[id] {
		return "connected"
	}
	if c.botErrors[id] {
		return "disconnected"
	}
	return "connecting"
}
