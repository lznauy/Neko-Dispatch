package obs

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"nekodispatch/cards"
	"nekodispatch/session"
)

func TestModelAndReasoningEffortAPI(t *testing.T) {
	ctx := t.Context()
	store := newStore(t)
	reg, err := cards.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	card, err := reg.Create(ctx, "模型设置")
	if err != nil {
		t.Fatal(err)
	}

	s := NewServer(store, store.Live, nil, "secret", "", nil)
	s.SetCards(reg, CardActions{
		Ask: func(context.Context, string, string, string, []session.Attachment, session.PreviewHandler) (session.TurnRecord, error) {
			return session.TurnRecord{}, nil
		},
		Delete: func(context.Context, string, string, string) error { return nil },
		Models: func(context.Context) (session.ModelCatalog, error) {
			return session.ModelCatalog{
				Active: "openai/main",
				Models: []session.ModelOption{{Name: "openai/main", Model: "gpt-5", ReasoningEffort: "medium", ReasoningEfforts: []string{"low", "medium", "high"}}},
			}, nil
		},
		SetModel: func(ctx context.Context, key, id string, model, effort *string) (cards.ConversationModel, error) {
			pref, err := reg.ConversationModelPreference(ctx, key, id)
			if err != nil {
				return pref, err
			}
			if model != nil {
				pref.Model = *model
				if effort == nil {
					pref.ReasoningEffort = ""
				}
			}
			if effort != nil {
				pref.ReasoningEffort = *effort
			}
			return pref, reg.SetConversationModelPreference(ctx, key, id, pref)
		},
	})
	h := s.Handler()
	req := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer secret")
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	// Catalog exposes reasoning metadata.
	w := req("GET", "/api/models", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"reasoning_efforts":["low","medium","high"]`) {
		t.Fatalf("GET /api/models: %d %s", w.Code, w.Body.String())
	}

	// Invalid payloads rejected with 400.
	for _, bad := range []string{
		`{"cardId":"` + card.ID + `"}`,
		`{"cardId":"` + card.ID + `","reasoningEffort":"turbo"}`,
		`{"cardId":"` + card.ID + `","reasoningEffort":" high "}`,
	} {
		if w := req("PUT", "/api/sessions/"+card.Key+"/model", bad); w.Code != 400 {
			t.Fatalf("expected 400 for %s, got %d %s", bad, w.Code, w.Body.String())
		}
	}

	// Effort-only update persists and surfaces in SessionDetail.
	w = req("PUT", "/api/sessions/"+card.Key+"/model", `{"cardId":"`+card.ID+`","reasoningEffort":"high"}`)
	if w.Code != 200 {
		t.Fatalf("PUT effort: %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		ModelPreference           string `json:"modelPreference"`
		ReasoningEffortPreference string `json:"reasoningEffortPreference"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.ModelPreference != "" || resp.ReasoningEffortPreference != "high" {
		t.Fatalf("unexpected effort response: %s (%v)", w.Body.String(), err)
	}

	w = req("GET", "/api/sessions/"+card.Key, "")
	if w.Code != 200 {
		t.Fatalf("GET session: %d %s", w.Code, w.Body.String())
	}
	var detail SessionDetail
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil || detail.ReasoningEffortPreference != "high" {
		t.Fatalf("detail reasoningEffortPreference=%q err=%v", detail.ReasoningEffortPreference, err)
	}

	// Switching model without effort resets reasoningEffortPreference.
	w = req("PUT", "/api/sessions/"+card.Key+"/model", `{"cardId":"`+card.ID+`","model":"openai/main"}`)
	if w.Code != 200 {
		t.Fatalf("PUT model: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.ModelPreference != "openai/main" || resp.ReasoningEffortPreference != "" {
		t.Fatalf("expected effort reset on model change: %s (%v)", w.Body.String(), err)
	}
}
