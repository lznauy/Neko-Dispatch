package cards

import "testing"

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
	if err := reg.SetModelPreference(ctx, child.Key, card.ID, "provider/alt"); err != nil {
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
	check := func(key, want string) {
		t.Helper()
		got, err := reg.ModelPreference(ctx, key, card.ID)
		if err != nil || got != want {
			t.Fatalf("preference=%q want %q: %v", got, want, err)
		}
	}
	check(card.Key, "")
	check(child.Key, "provider/alt")
	if err := reg.MarkDeleting(ctx, card.ID, "{}"); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetModelPreference(ctx, child.Key, card.ID, "provider/new"); err == nil {
		t.Fatal("accepted preference during deletion")
	}
	if err := reg.FinishDelete(ctx, card.ID); err != nil {
		t.Fatal(err)
	}
	check(child.Key, "")
}
