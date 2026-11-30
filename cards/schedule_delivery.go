package cards

import (
	"context"
	"database/sql"
	"errors"
	"sort"
)

const scheduleDeliverySchema = `
 CREATE TABLE IF NOT EXISTS wecom_private_contacts(bot TEXT NOT NULL, recipient TEXT NOT NULL, PRIMARY KEY(bot,recipient));
 CREATE TABLE IF NOT EXISTS schedule_destinations(plan TEXT PRIMARY KEY, bot TEXT NOT NULL, recipient TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS execution_destinations(execution TEXT PRIMARY KEY, bot TEXT NOT NULL, recipient TEXT NOT NULL);
 CREATE INDEX IF NOT EXISTS destination_by_bot ON execution_destinations(bot, execution);
 CREATE TRIGGER IF NOT EXISTS forget_schedule_destination AFTER DELETE ON schedules BEGIN DELETE FROM schedule_destinations WHERE plan=OLD.id; END;
 CREATE TRIGGER IF NOT EXISTS forget_execution_destination AFTER UPDATE OF status ON executions WHEN NEW.status='deleted'
 BEGIN DELETE FROM execution_destinations WHERE execution=NEW.id; END;`

type PrivateRecipient struct {
	Bot  string `json:"bot"`
	User string `json:"user"`
}

var ErrRecipient = errors.New("请选择此机器人已有的私聊")

func (r *Registry) setDestination(ctx context.Context, tx *sql.Tx, plan string, dest *PrivateRecipient) error {
	if dest == nil {
		_, err := tx.ExecContext(ctx, "DELETE FROM schedule_destinations WHERE plan=?", plan)
		return err
	}
	if dest.Bot == "" || dest.User == "" {
		return ErrRecipient
	}
	var known bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM wecom_private_contacts WHERE bot=? AND recipient=?) OR EXISTS(SELECT 1 FROM cards WHERE route=? AND source=? AND chat_type='single' AND deleting=0)`, dest.Bot, dest.User, r.WeComKey(dest.Bot, dest.User), WeCom).Scan(&known)
	if err != nil {
		return err
	}
	if !known {
		return ErrRecipient
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO schedule_destinations(plan,bot,recipient) VALUES(?,?,?) ON CONFLICT(plan) DO UPDATE SET bot=excluded.bot,recipient=excluded.recipient", plan, dest.Bot, dest.User)
	return err
}

func (r *Registry) SetScheduleDestination(ctx context.Context, id string, dest *PrivateRecipient) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists int
	if err = tx.QueryRowContext(ctx, "SELECT 1 FROM schedules WHERE id=?", id).Scan(&exists); err != nil {
		return err
	}
	if err = r.setDestination(ctx, tx, id, dest); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Registry) ClaimPrivateDelivery(ctx context.Context, bot string) (id, user, body string, err error) {
	err = r.db.QueryRowContext(ctx, `UPDATE executions SET delivery='sending' WHERE id=(
 SELECT e.id FROM execution_destinations d JOIN executions e ON e.id=d.execution JOIN cards c ON c.id=e.card_id
 WHERE d.bot=? AND c.deleting=0 AND e.status='completed' AND e.delivery='pending' ORDER BY e.rowid LIMIT 1)
 RETURNING id,(SELECT recipient FROM execution_destinations WHERE execution=executions.id),result`, bot).Scan(&id, &user, &body)
	return
}

// A chat can be a delivery target without activating an Agent or creating a task.
func (r *Registry) ObservePrivateContact(ctx context.Context, bot, user string) error {
	if bot == "" || user == "" {
		return ErrRecipient
	}
	_, err := r.db.ExecContext(ctx, "INSERT OR IGNORE INTO wecom_private_contacts VALUES(?,?)", bot, user)
	return err
}

type PrivateContact struct {
	User string `json:"user"`
	Name string `json:"name,omitempty"`
}

func (r *Registry) PrivateContacts(ctx context.Context, bot string) ([]PrivateContact, error) {
	chats, err := r.WeComChatCards(ctx, bot)
	if err != nil {
		return nil, err
	}
	users := map[string]string{}
	for _, chat := range chats {
		if chat.ChatType == "single" {
			users[chat.Target] = chat.SourceTags["wecomSenderName"]
		}
	}
	rows, err := r.db.QueryContext(ctx, "SELECT recipient FROM wecom_private_contacts WHERE bot=?", bot)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if _, ok := users[id]; !ok {
			users[id] = ""
		}
	}
	out := make([]PrivateContact, 0, len(users))
	for id, name := range users {
		out = append(out, PrivateContact{id, name})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name == out[j].Name {
			return out[i].User < out[j].User
		}
		return out[i].Name < out[j].Name
	})
	return out, rows.Err()
}
