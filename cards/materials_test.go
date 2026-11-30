package cards

import (
	"testing"

	"github.com/google/uuid"
)

func TestLegacyMaterialRuleDoesNotBlockTemplate(t *testing.T) {
	ctx := t.Context()
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	d, err := r.SaveDefinition(ctx, "", 0, "周报", "从项目工具获取本周进展", "default")
	if err != nil {
		t.Fatal(err)
	}
	// A database upgraded from the version that stored upstream requirements.
	_, err = r.db.ExecContext(ctx, `CREATE TABLE definition_materials(definition_id TEXT,version INTEGER,upstream TEXT,period TEXT)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.db.ExecContext(ctx, `INSERT INTO definition_materials VALUES(?,?,?,?)`, d.ID, d.Version, "missing", "week")
	if err != nil {
		t.Fatal(err)
	}
	prompt, _, err := r.ChatTemplate(ctx, d.ID)
	if err != nil || prompt != d.prompt() {
		t.Fatalf("chat prompt %q, error %v", prompt, err)
	}
	id, err := r.RunDefinition(ctx, d.ID, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	run, err := r.ClaimReady(ctx, []string{ScheduleQueue})
	if err != nil || run.ID != id || run.Prompt != d.prompt() {
		t.Fatal(run, err)
	}
	frozen, err := r.ExecutionMaterials(ctx, id)
	if err != nil || frozen != nil {
		t.Fatal(frozen, err)
	}
	_, err = r.db.ExecContext(ctx, `INSERT INTO execution_materials VALUES(?,?)`, "historic", `{"title":"日报","items":[{"id":"old","body":"历史日报"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	frozen, err = r.ExecutionMaterials(ctx, "historic")
	if err != nil || frozen == nil || len(frozen.Items) != 1 || frozen.Items[0].Body != "历史日报" {
		t.Fatal(frozen, err)
	}
}
