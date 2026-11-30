package obs

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"nekodispatch/cards"
)

func (s *Server) handleSchedules(w http.ResponseWriter, r *http.Request) {
	if s.cards == nil {
		writeError(w, 503, "任务库不可用")
		return
	}
	if r.Method == http.MethodGet {
		if !s.managementAccess() {
			writeError(w, 403, "需要后台管理权限")
			return
		}
		plans, err := s.cards.Schedules(r.Context())
		if err != nil {
			writeError(w, 503, "读取计划失败")
			return
		}
		writeJSON(w, 200, map[string]any{"schedules": plans, "writable": s.cardWrites()})
		return
	}
	if !writeAllowed(w, r, s.cardWrites()) {
		return
	}
	var err error
	if r.Pattern == "PUT /api/sources/schedules/{id}/destination" {
		var in struct {
			Destination *cards.PrivateRecipient `json:"destination"`
		}
		// An omitted destination is invalid. Explicit null selects dashboard only.
		in.Destination = &cards.PrivateRecipient{}
		if !readInput(w, r, &in, 4096) {
			return
		}
		if !s.validRecipientConnection(in.Destination) {
			err = cards.ErrRecipient
		} else {
			err = s.cards.SetScheduleDestination(r.Context(), r.PathValue("id"), in.Destination)
		}
	} else if r.Pattern == "POST /api/sources/schedules/{id}/runs" {
		var in struct{ RequestID string }
		if !readInput(w, r, &in, 1024) {
			return
		}
		var run cards.ScheduleRunReceipt
		run, err = s.cards.RunScheduleNow(r.Context(), r.PathValue("id"), in.RequestID, time.Now())
		if err == nil {
			if s.definitionWake != nil {
				s.definitionWake()
			}
			writeJSON(w, http.StatusAccepted, run)
			return
		}
	} else if r.Method == http.MethodPut {
		var in struct{ DefinitionID string }
		if !readInput(w, r, &in, 1024) {
			return
		}
		err = s.cards.SetScheduleDefinition(r.Context(), r.PathValue("id"), in.DefinitionID)
	} else if r.Method == http.MethodDelete {
		err = s.cards.DeleteSchedule(r.Context(), r.PathValue("id"))
	} else {
		var in cards.ScheduleInput
		if !readInput(w, r, &in, 128<<10) {
			return
		}
		if !s.validRecipientConnection(in.Destination) {
			err = cards.ErrRecipient
		} else {
			err = s.cards.CreateSchedule(r.Context(), in, time.Now())
		}
	}
	switch {
	case errors.Is(err, cards.ErrManualSchedule), errors.Is(err, cards.ErrScheduleBusy):
		writeError(w, 409, err.Error())
	case errors.Is(err, cards.ErrRunRequest), errors.Is(err, cards.ErrRecipient), errors.Is(err, cards.ErrSchedule), errors.Is(err, cards.ErrWorkspace):
		writeError(w, 400, err.Error())
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, 404, "计划或任务定义不存在")
	case err != nil:
		writeError(w, 503, "保存计划失败")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) handleScheduleTrial(w http.ResponseWriter, r *http.Request) {
	if !s.definitionAccess(w, r) {
		return
	}
	ctx, id := r.Context(), r.PathValue("id")
	var data any
	var err error
	status := http.StatusOK
	if r.Method == http.MethodGet {
		at, parseErr := strconv.ParseInt(r.URL.Query().Get("at"), 10, 64)
		if parseErr != nil {
			writeError(w, 400, "请选择模拟触发时间")
			return
		}
		data, err = s.cards.PreviewScheduleTrial(ctx, id, at, s.actions.WorkspacePath)
	} else {
		var in struct {
			RequestID, Revision string
			At                  int64
		}
		if !readInput(w, r, &in, 2048) {
			return
		}
		data, err = s.cards.RunScheduleTrial(ctx, id, in.RequestID, in.Revision, in.At, s.actions.WorkspacePath)
		if err == nil && s.definitionWake != nil {
			s.definitionWake()
		}
		status = http.StatusAccepted
	}
	switch {
	case errors.Is(err, cards.ErrTrialInput), errors.Is(err, cards.ErrWorkspace):
		writeError(w, 400, err.Error())
	case errors.Is(err, cards.ErrTrialChanged), errors.Is(err, cards.ErrConflict), errors.Is(err, cards.ErrDeleted):
		writeError(w, 409, err.Error())
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, 404, "计划或任务模板不存在")
	case err != nil:
		writeError(w, 503, "无法读取试跑配置或保存执行")
	default:
		writeJSON(w, status, data)
	}
}

func (s *Server) validRecipientConnection(dest *cards.PrivateRecipient) bool {
	if dest == nil {
		return true
	}
	if s.channelManager != nil {
		for _, c := range s.channelManager.Channels() {
			if c.Type == "wecom" && c.ID == dest.Bot {
				return true
			}
		}
	}
	return false
}
func (s *Server) privateRecipients(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.cardWrites() {
		writeError(w, 403, "需要任务写入权限")
		return
	}
	id := r.PathValue("id")
	if !s.validRecipientConnection(&cards.PrivateRecipient{Bot: id}) {
		writeError(w, 404, "找不到机器人")
		return
	}
	contacts, err := s.cards.PrivateContacts(r.Context(), id)
	if err != nil {
		writeError(w, 503, "无法读取私聊")
		return
	}
	writeJSON(w, 200, contacts)
}
