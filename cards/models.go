package cards

import (
	"context"
	"database/sql"
	"errors"
)

// ModelPreference belongs to the conversation route, including a card's root conversation.
func (r *Registry) ModelPreference(ctx context.Context, key, id string) (string, error) {
	var value string
	err := r.db.QueryRowContext(ctx, "SELECT model FROM conversation_models WHERE route=? AND card_id=?", key, id).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func (r *Registry) SetModelPreference(ctx context.Context, key, id, name string) error {
	// Check ownership and the deletion fence in the write itself, including when
	// the same WeCom route is recreated under a new card identity.
	if name == "" {
		_, err := r.db.ExecContext(ctx, "DELETE FROM conversation_models WHERE route=? AND card_id=?", key, id)
		return err
	}
	res, err := r.db.ExecContext(ctx, `INSERT INTO conversation_models(route,card_id,model)
 SELECT ?,id,? FROM cards WHERE id=? AND deleting=0 AND
 (route=? OR EXISTS(SELECT 1 FROM conversations WHERE route=? AND card_id=cards.id))
 ON CONFLICT(route) DO UPDATE SET card_id=excluded.card_id,model=excluded.model`, key, name, id, key, key)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return errors.New("任务已变更，请刷新")
	}
	return err
}
