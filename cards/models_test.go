package cards

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestModelPreferenceTracksConversationAndCardIdentity(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	reg, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if reg != nil {
			reg.Close()
		}
	}()
	card, err := reg.Create(ctx, "one")
	if err != nil {
		t.Fatal(err)
	}
	child, err := reg.NewConversation(ctx, card.Key, card.ID, "two")
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.SetConversationModelPreference(ctx, child.Key, card.ID, ConversationModel{Model: "provider/alt", ReasoningEffort: "high"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetConversationModelPreference(ctx, card.Key, card.ID, ConversationModel{ReasoningEffort: "auto"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetModelPreference(ctx, child.Key, "replaced-card", "provider/wrong"); err == nil {
		t.Fatal("accepted stale card identity")
	}
	reg.Close()
	reg, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	check := func(key string, want ConversationModel) {
		t.Helper()
		got, err := reg.ConversationModelPreference(ctx, key, card.ID)
		if err != nil || got != want {
			t.Fatalf("preference=%+v want %+v: %v", got, want, err)
		}
	}
	check(card.Key, ConversationModel{ReasoningEffort: "auto"})
	check(child.Key, ConversationModel{Model: "provider/alt", ReasoningEffort: "high"})
	if err := reg.SetConversationModelPreference(ctx, card.Key, card.ID, ConversationModel{}); err != nil {
		t.Fatal(err)
	}
	check(card.Key, ConversationModel{})
	if err := reg.MarkDeleting(ctx, card.ID, "{}"); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetModelPreference(ctx, child.Key, card.ID, "provider/new"); err == nil {
		t.Fatal("accepted preference during deletion")
	}
	if err := reg.FinishDelete(ctx, card.ID); err != nil {
		t.Fatal(err)
	}
	check(child.Key, ConversationModel{})
}

func TestOpenMigratesLegacyConversationModelsSchema(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "cards.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE cards(route TEXT PRIMARY KEY,id TEXT NOT NULL UNIQUE,source TEXT NOT NULL,title TEXT NOT NULL,deleting INTEGER NOT NULL DEFAULT 0,delete_target TEXT NOT NULL DEFAULT '');
		CREATE TABLE conversation_models(route TEXT PRIMARY KEY,card_id TEXT NOT NULL,model TEXT NOT NULL);
		INSERT INTO cards(route,id,source,title) VALUES('agent-1','1','dashboard','old');
		INSERT INTO conversation_models(route,card_id,model) VALUES('agent-1','1','openai/main');`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reg, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	got, err := reg.ConversationModelPreference(t.Context(), "agent-1", "1")
	if err != nil || got != (ConversationModel{Model: "openai/main"}) {
		t.Fatalf("migrated preference = %+v, %v", got, err)
	}
	if err := reg.SetConversationModelPreference(t.Context(), "agent-1", "1", ConversationModel{Model: "openai/main", ReasoningEffort: "medium"}); err != nil {
		t.Fatal(err)
	}
	got, err = reg.ConversationModelPreference(t.Context(), "agent-1", "1")
	if err != nil || got != (ConversationModel{Model: "openai/main", ReasoningEffort: "medium"}) {
		t.Fatalf("updated preference = %+v, %v", got, err)
	}
}

func TestSetConversationRoleResetsReasoningEffortWhenModelChanges(t *testing.T) {
	ctx := t.Context()
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	card, err := reg.Create(ctx, "角色切换测试")
	if err != nil {
		t.Fatal(err)
	}
	plainRole, err := reg.CreateRoleWithPolicy(ctx, "普通角色", "说明", RolePolicy{})
	if err != nil {
		t.Fatal(err)
	}
	modelRole, err := reg.CreateRoleWithPolicy(ctx, "固定模型角色", "说明", RolePolicy{Model: "anthropic/opus"})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.SetConversationModelPreference(ctx, card.Key, card.ID, ConversationModel{Model: "openai/main", ReasoningEffort: "high"}); err != nil {
		t.Fatal(err)
	}
	// Switching to a role without a model override preserves reasoning effort.
	if err := reg.SetConversationRole(ctx, card.Key, card.ID, plainRole); err != nil {
		t.Fatal(err)
	}
	got, err := reg.ConversationModelPreference(ctx, card.Key, card.ID)
	if err != nil || got != (ConversationModel{Model: "openai/main", ReasoningEffort: "high"}) {
		t.Fatalf("plain role altered preference: %+v %v", got, err)
	}
	// Switching to a role with a different model override resets reasoning effort.
	if err := reg.SetConversationRole(ctx, card.Key, card.ID, modelRole); err != nil {
		t.Fatal(err)
	}
	got, err = reg.ConversationModelPreference(ctx, card.Key, card.ID)
	if err != nil || got != (ConversationModel{Model: "openai/main"}) {
		t.Fatalf("model role kept stale reasoning effort: %+v %v", got, err)
	}
	// Effort chosen for the role's model is also cleared when switching back to default.
	if err := reg.SetConversationModelPreference(ctx, card.Key, card.ID, ConversationModel{Model: "openai/main", ReasoningEffort: "xhigh"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetConversationRole(ctx, card.Key, card.ID, AgentRole{}); err != nil {
		t.Fatal(err)
	}
	got, err = reg.ConversationModelPreference(ctx, card.Key, card.ID)
	if err != nil || got != (ConversationModel{Model: "openai/main"}) {
		t.Fatalf("returning to default kept role reasoning effort: %+v %v", got, err)
	}
}
