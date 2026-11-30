package obs

import (
	"database/sql"
	"errors"
	"mime"
	"net/http"
	"time"

	"nekodispatch/cards"
	"nekodispatch/external"
)

// SourceItem identifies an activation source by kind and instance ID. Each
// adapter retains its own configuration and lifecycle.
type SourceItem struct {
	Type       string          `json:"type"`
	ID         string          `json:"id"`
	Title      string          `json:"title"`
	Status     string          `json:"status"`
	Connection *ChannelInfo    `json:"connection,omitempty"`
	Schedule   *cards.Schedule `json:"schedule,omitempty"`
}

func (s *Server) listSources(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.managementAccess() {
		writeError(w, 403, "需要后台管理权限")
		return
	}
	items := []SourceItem{}
	if s.channelManager != nil {
		for _, c := range s.channelManager.Channels() {
			title := c.ID
			if len(c.Names) > 0 {
				title = c.Names[0]
			}
			items = append(items, SourceItem{Type: c.Type, ID: c.ID, Title: title, Status: c.Status, Connection: &c})
		}
	}
	if s.cards != nil {
		plans, err := s.cards.Schedules(r.Context())
		if err != nil {
			writeError(w, 503, "读取定时激活源失败")
			return
		}
		for _, p := range plans {
			status := "scheduled"
			if p.Paused {
				status = "disabled"
				if p.IntervalMinutes == 0 && p.NextAt <= time.Now().Unix() {
					status = "expired"
				}
			} else if !p.Enabled {
				status = "triggered"
			}
			items = append(items, SourceItem{Type: "schedule", ID: p.ID, Title: p.Title, Status: status, Schedule: &p})
		}
	}
	writeJSON(w, 200, map[string]any{"sources": items, "manageConnections": s.channelManager != nil && s.channelWrites, "manageSchedules": s.cards != nil && s.cardWrites()})
}

func (s *Server) setSourceEnabled(w http.ResponseWriter, r *http.Request) {
	kind, id := r.PathValue("kind"), r.PathValue("id")
	allowed := s.channelManager != nil && s.channelWrites && s.managementAccess()
	switch kind {
	case "schedule":
		allowed = s.cardWrites()
	case "wecom", "webhook", "external", "a2a":
	default:
		writeError(w, 404, "未知激活源类型")
		return
	}
	if !writeAllowed(w, r, allowed) {
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if !readInput(w, r, &in, 1024) {
		return
	}
	if in.Enabled == nil {
		writeError(w, 400, "请指定 enabled")
		return
	}
	var err error
	if kind == "schedule" {
		err = s.cards.SetScheduleEnabled(r.Context(), id, *in.Enabled, time.Now())
	} else {
		err = s.channelManager.SetChannelEnabled(r.Context(), kind, id, *in.Enabled)
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, 404, "激活源不存在")
	case errors.Is(err, cards.ErrScheduleWorkspace), errors.Is(err, cards.ErrScheduleEnded), errors.Is(err, ErrChannelConflict):
		writeError(w, 409, err.Error())
	case err != nil:
		writeError(w, 503, "更新激活源失败")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) hookDiagnostics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.managementAccess() {
		writeError(w, 403, "需要后台管理权限")
		return
	}
	if s.external == nil {
		writeError(w, 503, "Webhook 服务不可用")
		return
	}
	var data any
	var err error
	if r.Method == http.MethodPost {
		media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if media != "application/json" {
			writeError(w, 415, "需要 application/json")
			return
		}
		if err := http.NewCrossOriginProtection().Check(r); err != nil {
			writeError(w, 403, "请从本面板测试规则")
			return
		}
		data, err = s.external.PreviewHook(r.Context(), r.PathValue("id"), http.MaxBytesReader(w, r.Body, external.HookBodyLimit))
	} else {
		data, err = s.external.HookReceipts(r.Context(), r.PathValue("id"))
	}
	switch {
	case errors.Is(err, external.ErrHookSample):
		writeError(w, 400, err.Error())
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, 404, "找不到该 Webhook 激活源")
	case err != nil:
		writeError(w, 503, "无法读取 Webhook 诊断数据")
	default:
		writeJSON(w, 200, data)
	}
}
