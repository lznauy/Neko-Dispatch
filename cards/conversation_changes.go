package cards

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
)

// An unmaterialized root represents the original conversation in older tasks.
// Once deleted, an empty root title retains the stable task URL as a landing page.
const activeConversation = `SELECT id FROM cards WHERE id=? AND source='dashboard' AND deleting=0
 AND (route=? OR EXISTS(SELECT 1 FROM conversations WHERE card_id=cards.id AND route=?))
 AND NOT EXISTS(SELECT 1 FROM conversations WHERE card_id=cards.id AND route=? AND title='')
 AND NOT EXISTS(SELECT 1 FROM deleting_conversations WHERE card_id=cards.id AND route=?)`

func (r *Registry) ConversationAvailable(ctx context.Context, key, id string) (bool, error) {
	var ok bool
	err := r.db.QueryRowContext(ctx, "SELECT EXISTS("+activeConversation+")", id, key, key, key, key).Scan(&ok)
	return ok, err
}

func (r *Registry) RenameConversation(ctx context.Context, key, id, title string) error {
	res, err := r.db.ExecContext(ctx, `INSERT INTO conversations(route,title,card_id) SELECT ?,?,id FROM (`+activeConversation+`)
 WHERE true ON CONFLICT(route) DO UPDATE SET title=excluded.title`, key, title, id, key, key, key, key)
	return conversationChanged(res, err)
}

func conversationChanged(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return errors.New("对话已变更或正在删除，请刷新")
	}
	return err
}

func (r *Registry) PendingConversationDelete(ctx context.Context, key, id string) (string, bool, error) {
	var target string
	err := r.db.QueryRowContext(ctx, "SELECT target FROM deleting_conversations WHERE route=? AND card_id=?", key, id).Scan(&target)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return target, err == nil, err
}

func (r *Registry) MarkConversationDelete(ctx context.Context, key, id, target string) error {
	res, err := r.db.ExecContext(ctx, `INSERT INTO deleting_conversations(route,target,card_id) SELECT ?,?,id FROM (`+activeConversation+`)
 WHERE NOT EXISTS(SELECT 1 FROM executions WHERE card_id=? AND route=? AND status IN ('queued','running'))`, key, target, id, key, key, key, key, id, key)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return errors.New("对话已变更或有待执行的任务，请稍后刷新")
	}
	return err
}

func (r *Registry) FinishConversationDelete(ctx context.Context, c Card, key string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "DELETE FROM deleting_conversations WHERE route=? AND card_id=?", key, c.ID)
	if err := conversationChanged(res, err); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM conversation_models WHERE route=? AND card_id=?", key, c.ID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM conversation_roles WHERE route=? AND card_id=?", key, c.ID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM conversation_role_packages WHERE route=? AND card_id=?", key, c.ID); err != nil {
		return err
	}
	if key == c.Key {
		_, err = tx.ExecContext(ctx, `INSERT INTO conversations(route,card_id,title) VALUES(?,?,'') ON CONFLICT(route) DO UPDATE SET title=''`, key, c.ID)
	} else {
		_, err = tx.ExecContext(ctx, "DELETE FROM conversations WHERE route=? AND card_id=?", key, c.ID)
	}
	if err != nil {
		return err
	}
	// Keep the task usable when its last conversation is deleted. Use a fresh
	// route so an old browser request cannot write into the replacement.
	_, err = tx.ExecContext(ctx, `INSERT INTO conversations(route,card_id,title) SELECT ?,?,'初始对话'
 WHERE EXISTS(SELECT 1 FROM conversations WHERE route=? AND card_id=? AND title='')
 AND NOT EXISTS(SELECT 1 FROM conversations WHERE card_id=? AND title<>'')`, "dialog-"+uuid.NewString(), c.ID, c.Key, c.ID, c.ID)
	if err != nil {
		return err
	}
	return tx.Commit()
}
