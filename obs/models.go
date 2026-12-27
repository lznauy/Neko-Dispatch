package obs

import (
	"net/http"
	"strings"

	"nekodispatch/session"
)

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r, s.cardWrites() && s.actions.Models != nil) {
		return
	}
	catalog, err := s.actions.Models(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	writeJSON(w, 200, catalog)
}

func (s *Server) handleSetModel(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r, s.cardWrites() && s.actions.SetModel != nil) {
		return
	}
	var in struct {
		CardID          string  `json:"cardId"`
		Model           *string `json:"model"`
		ReasoningEffort *string `json:"reasoningEffort"`
	}
	if !readInput(w, r, &in, 2048) {
		return
	}
	if in.CardID == "" || (in.Model == nil && in.ReasoningEffort == nil) ||
		(in.Model != nil && strings.TrimSpace(*in.Model) != *in.Model) {
		writeError(w, 400, "缺少有效的任务或模型标识")
		return
	}
	if in.ReasoningEffort != nil {
		normalized, ok := session.NormalizeReasoningEffort(*in.ReasoningEffort)
		if !ok {
			writeError(w, 400, "不支持的思考强度")
			return
		}
		in.ReasoningEffort = &normalized
	}
	key := r.PathValue("chatID")
	c, err := s.cards.Lookup(r.Context(), key)
	if err != nil || c.ID != in.CardID || c.Deleting {
		writeError(w, 409, "任务已变更，请刷新")
		return
	}
	pref, err := s.actions.SetModel(r.Context(), key, in.CardID, in.Model, in.ReasoningEffort)
	if err != nil {
		writeError(w, 409, err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{
		"modelPreference":           pref.Model,
		"reasoningEffortPreference": pref.ReasoningEffort,
	})
}
