package cards

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// Older executions retain the exact inputs used at the time.
const materialSchema = `
CREATE TABLE IF NOT EXISTS execution_materials(execution TEXT PRIMARY KEY, snapshot TEXT NOT NULL);
CREATE TRIGGER IF NOT EXISTS forget_materials AFTER UPDATE OF status ON executions WHEN NEW.status='deleted'
 BEGIN DELETE FROM execution_materials WHERE execution=NEW.id; END;`

type MaterialItem struct {
	ID      string `json:"id"`
	CardKey string `json:"cardKey,omitempty"`
	Title   string `json:"title"`
	At      int64  `json:"at"`
	Day     string `json:"day"`
	Body    string `json:"body,omitempty"`
}

type MaterialSet struct {
	Title     string         `json:"title"`
	From      string         `json:"from"`
	Through   string         `json:"through"`
	Items     []MaterialItem `json:"items"`
	EmptyDays []string       `json:"emptyDays,omitempty"`
	Issue     string         `json:"issue,omitempty"`
}

func (r *Registry) ExecutionMaterials(ctx context.Context, id string) (*MaterialSet, error) {
	var raw string
	err := r.db.QueryRowContext(ctx, "SELECT snapshot FROM execution_materials WHERE execution=?", id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var set MaterialSet
	if err = json.Unmarshal([]byte(raw), &set); err != nil {
		return nil, err
	}
	// The frozen copy survives upstream deletion. Only link to available originals.
	rows, err := r.db.QueryContext(ctx, `SELECT e.id,c.route FROM json_each(?,'$.items') i JOIN executions e ON e.id=json_extract(i.value,'$.id') JOIN cards c ON c.id=e.card_id WHERE c.deleting=0`, raw)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	live := map[string]string{}
	for rows.Next() {
		var id, key string
		if err := rows.Scan(&id, &key); err != nil {
			return nil, err
		}
		live[id] = key
	}
	for i := range set.Items {
		set.Items[i].CardKey = live[set.Items[i].ID]
	}
	return &set, rows.Err()
}
