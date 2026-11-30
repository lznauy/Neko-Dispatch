package obs

import (
	"context"
	"database/sql"
	"errors"
)

func (s *Store) CardKeys(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT chat_id FROM sessions")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func (s *Store) LastCardSession(ctx context.Context, key string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, "SELECT session_id FROM sessions WHERE chat_id=?", key).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// A recorded binding also protects an offline conversation whose mapping
// is missing and would otherwise be recovered from this table on resume.
func (s *Store) OtherSessionOwner(ctx context.Context, key, sid string) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sessions WHERE session_id=? AND chat_id<>?)", sid, key).Scan(&found)
	return found, err
}

func (s *Store) DeleteCardHistory(ctx context.Context, key string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, query := range []string{"DELETE FROM turn_files WHERE chat_id=?", "DELETE FROM turns WHERE chat_id=?", "DELETE FROM events WHERE chat_id=?", "DELETE FROM sessions WHERE chat_id=?"} {
		if _, err = tx.ExecContext(ctx, query, key); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) HasTaskActivity(ctx context.Context, route string) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sessions WHERE chat_id=?) OR EXISTS(SELECT 1 FROM turns WHERE chat_id=?)", route, route).Scan(&found)
	return found, err
}
