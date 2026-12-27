package cards

import (
	"database/sql"
	"errors"
	"os"
	"strings"
	"unicode/utf8"
)

var ErrTags = errors.New("每个任务最多 12 个标签，每个标签为 1 至 80 个字符")

func normalizeTags(tags []string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if tag == "" || utf8.RuneCountInString(tag) > 80 {
			return nil, ErrTags
		}
		if !seen[tag] {
			out = append(out, tag)
			seen[tag] = true
		}
	}
	if len(out) > 12 {
		return nil, ErrTags
	}
	return out, nil
}

func migrateCardMetadata(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var hasType, hasTags, hasGroupName, hasSourceTags, hasLegacyCWD bool
	err = tx.QueryRow(`SELECT count(*) FILTER(WHERE name='chat_type'),count(*) FILTER(WHERE name='tags'),
		count(*) FILTER(WHERE name='group_name'), count(*) FILTER(WHERE name='source_tags'),count(*) FILTER(WHERE name='legacy_cwd') FROM pragma_table_info('cards')`).Scan(&hasType, &hasTags, &hasGroupName, &hasSourceTags, &hasLegacyCWD)
	if err != nil {
		return err
	}
	if !hasType {
		if _, err = tx.Exec("ALTER TABLE cards ADD COLUMN chat_type TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	if !hasTags {
		if _, err = tx.Exec("ALTER TABLE cards ADD COLUMN tags TEXT NOT NULL DEFAULT '[]'"); err != nil {
			return err
		}
	}
	if !hasSourceTags {
		if _, err = tx.Exec("ALTER TABLE cards ADD COLUMN source_tags TEXT NOT NULL DEFAULT '{}'"); err != nil {
			return err
		}
	}
	for _, table := range []string{"cards", "schedules"} {
		var exists bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name='workspace_id')", table).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			if _, err := tx.Exec("ALTER TABLE " + table + " ADD COLUMN workspace_id TEXT NOT NULL DEFAULT ''"); err != nil {
				return err
			}
		}
	}
	// Earlier versions recorded only the directory, without its registration source.
	var workspaceOrigin bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('workspaces') WHERE name='origin')").Scan(&workspaceOrigin); err != nil {
		return err
	}
	if !workspaceOrigin {
		if _, err := tx.Exec("ALTER TABLE workspaces ADD COLUMN origin TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	var pausedColumn bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('schedules') WHERE name='paused')").Scan(&pausedColumn); err != nil {
		return err
	}
	if !pausedColumn {
		if _, err := tx.Exec("ALTER TABLE schedules ADD COLUMN paused INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
	}
	var effortColumn bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('conversation_models') WHERE name='reasoning_effort')").Scan(&effortColumn); err != nil {
		return err
	}
	if !effortColumn {
		if _, err := tx.Exec("ALTER TABLE conversation_models ADD COLUMN reasoning_effort TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	// Unbound tasks predating per-task defaults may have files in the daemon's cwd.
	if !hasLegacyCWD {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		if _, err = tx.Exec("ALTER TABLE cards ADD COLUMN legacy_cwd TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
		if _, err = tx.Exec("UPDATE cards SET legacy_cwd=? WHERE workspace_id='' AND source<>?", cwd, External); err != nil {
			return err
		}
	}
	if hasGroupName {
		if _, err = tx.Exec(`UPDATE cards SET tags=json_insert(tags,'$[#]',group_name)
			WHERE group_name<>'' AND NOT EXISTS(SELECT 1 FROM json_each(cards.tags) WHERE value=cards.group_name);
			ALTER TABLE cards DROP COLUMN group_name;`); err != nil {
			return err
		}
	}
	return tx.Commit()
}
