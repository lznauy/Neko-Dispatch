package cards

import (
	"context"
	"database/sql"
	"errors"
)

// ConversationModel holds a conversation's durable model and reasoning effort overrides.
// Empty values inherit the configured default (NekoCode active model or model's default effort).
type ConversationModel struct {
	Model           string
	ReasoningEffort string
}

// ConversationModelPreference belongs to the conversation route, including a card's root conversation.
func (r *Registry) ConversationModelPreference(ctx context.Context, key, id string) (ConversationModel, error) {
	var pref ConversationModel
	err := r.db.QueryRowContext(ctx, "SELECT model,reasoning_effort FROM conversation_models WHERE route=? AND card_id=?", key, id).Scan(&pref.Model, &pref.ReasoningEffort)
	if errors.Is(err, sql.ErrNoRows) {
		return ConversationModel{}, nil
	}
	return pref, err
}

func (r *Registry) SetConversationModelPreference(ctx context.Context, key, id string, pref ConversationModel) error {
	// Check ownership and the deletion fence in the write itself, including when
	// the same WeCom route is recreated under a new card identity.
	if pref.Model == "" && pref.ReasoningEffort == "" {
		_, err := r.db.ExecContext(ctx, "DELETE FROM conversation_models WHERE route=? AND card_id=?", key, id)
		return err
	}
	res, err := r.db.ExecContext(ctx, `INSERT INTO conversation_models(route,card_id,model,reasoning_effort)
 SELECT ?,id,?,? FROM cards WHERE id=? AND deleting=0 AND
 (route=? OR EXISTS(SELECT 1 FROM conversations WHERE route=? AND card_id=cards.id))
 ON CONFLICT(route) DO UPDATE SET card_id=excluded.card_id,model=excluded.model,reasoning_effort=excluded.reasoning_effort`, key, pref.Model, pref.ReasoningEffort, id, key, key)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return errors.New("任务已变更，请刷新")
	}
	return err
}

// ModelPreference belongs to the conversation route, including a card's root conversation.
func (r *Registry) ModelPreference(ctx context.Context, key, id string) (string, error) {
	pref, err := r.ConversationModelPreference(ctx, key, id)
	return pref.Model, err
}

func (r *Registry) SetModelPreference(ctx context.Context, key, id, name string) error {
	return r.SetConversationModelPreference(ctx, key, id, ConversationModel{Model: name})
}
