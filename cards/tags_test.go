package cards

import (
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestTagUpgradePreservesGroupNameOnce(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "cards.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE cards(route TEXT PRIMARY KEY,id TEXT NOT NULL UNIQUE,source TEXT NOT NULL,title TEXT NOT NULL,deleting INTEGER NOT NULL DEFAULT 0,delete_target TEXT NOT NULL DEFAULT '',chat_type TEXT NOT NULL DEFAULT '',group_name TEXT NOT NULL DEFAULT '');
 INSERT INTO cards(route,id,source,title,group_name) VALUES ('a','1','wecom','任务','销售,华东');`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for i := 0; i < 2; i++ {
		r, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		c, err := r.Lookup(ctx, "a")
		want := []string{"销售,华东"}
		if i == 1 {
			want = []string{"复核"}
		}
		if err != nil || !slices.Equal(c.Tags, want) || c.ChatType != "" || c.LegacyCWD != cwd {
			t.Fatal(c, err)
		}
		if err = r.Edit(ctx, c.Key, c.ID, c.Title, []string{" 复核 ", "复核"}); err != nil {
			t.Fatal(err)
		}
		if err = r.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
