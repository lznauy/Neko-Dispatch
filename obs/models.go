package obs

import (
	"net/http"
	"strings"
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
		CardID string  `json:"cardId"`
		Model  *string `json:"model"`
	}
	if !readInput(w, r, &in, 2048) {
		return
	}
	if in.CardID == "" || in.Model == nil || strings.TrimSpace(*in.Model) != *in.Model {
		writeError(w, 400, "缺少有效的任务或模型标识")
		return
	}
	key := r.PathValue("chatID")
	c, err := s.cards.Lookup(r.Context(), key)
	if err != nil || c.ID != in.CardID || c.Deleting {
		writeError(w, 409, "任务已变更，请刷新")
		return
	}
	if err = s.actions.SetModel(r.Context(), key, in.CardID, *in.Model); err != nil {
		writeError(w, 409, err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"modelPreference": *in.Model})
}
