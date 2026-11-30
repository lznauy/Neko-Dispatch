package cards

import "testing"

func TestLegacyBotOwnershipSurvivesRestartAndRename(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	old, err := r.EnsureGroup(ctx, "group")
	if err != nil {
		t.Fatal(err)
	}
	if err = r.BindLegacy(ctx, "", []string{"other", "original"}); err == nil {
		t.Fatal("inferred an ambiguous owner")
	}
	if err = r.BindLegacy(ctx, "original", []string{"other", "original"}); err != nil {
		t.Fatal(err)
	}
	if r.WeComKey("original", "group") != old.Key {
		t.Fatal("changed legacy workspace")
	}
	other, err := r.EnsureGroup(ctx, r.WeComKey("other", "group"))
	if err != nil {
		t.Fatal(err)
	}
	if other.ID == old.ID || other.Target != "group" || other.BotID != "other" || other.Title != "group" {
		t.Fatal("bot identities merged")
	}
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
	r, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err = r.BindLegacy(ctx, "", []string{"other"}); err != nil {
		t.Fatal(err)
	}
	got, err := r.Lookup(ctx, old.Key)
	if err != nil || got.ID != old.ID || got.BotID != "original" {
		t.Fatal("unconfigured robot's history changed", err)
	}
	if err = r.BindLegacy(ctx, "other", nil); err == nil {
		t.Fatal("overwrote original owner")
	}
}

func TestCardTagsAndObservedType(t *testing.T) {
	ctx := t.Context()
	r, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	c, err := r.EnsureGroup(ctx, "old")
	if err != nil || c.ChatType != "" {
		t.Fatal(c, err)
	}
	if err = r.Edit(ctx, c.Key, c.ID, "任务A", []string{"讨论组"}); err != nil {
		t.Fatal(err)
	}
	if err = r.ObserveChatType(ctx, c, "group"); err != nil {
		t.Fatal(err)
	}
	list, err := r.List(ctx)
	c = list[c.Key]
	if err != nil || len(c.Tags) != 1 || c.Tags[0] != "讨论组" || c.Title != "任务A" || c.ChatType != "group" {
		t.Fatal(c, err)
	}
	if err = r.ObserveChatType(ctx, c, "single"); err != nil {
		t.Fatal(err)
	}
	c, err = r.Lookup(ctx, c.Key)
	if err != nil || len(c.Tags) != 1 || c.Tags[0] != "讨论组" || c.Title != "任务A" || c.ChatType != "single" {
		t.Fatal(c, err)
	}
	if err = r.Edit(ctx, c.Key, c.ID, "其他", []string{}); err != nil {
		t.Fatal(err)
	}
	c, err = r.Lookup(ctx, c.Key)
	if err != nil || len(c.Tags) != 0 || c.ChatType != "single" {
		t.Fatal(c, err)
	}
}

func TestGroupNameTagSurvivesEditsAndRestart(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	key := r.WeComKey("bot", "group")
	card, err := r.EnsureGroup(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.ObserveChatType(ctx, card, "group"); err != nil {
		t.Fatal(err)
	}
	if err = r.SetWeComChatName(ctx, card.ID, "group", "旧名"); err != nil {
		t.Fatal(err)
	}
	card, err = r.Lookup(ctx, key)
	if err != nil || card.Title != "旧名" || card.SourceTags["wecomChatId"] != "group" || card.Key != key {
		t.Fatal(card, err)
	}
	// A tag-only edit made from a stale view cannot freeze a previous group name.
	if err = r.Edit(ctx, key, card.ID, "", []string{"手动标签"}); err != nil {
		t.Fatal(err)
	}
	if err = r.SetWeComChatName(ctx, card.ID, "group", "更新群名"); err != nil {
		t.Fatal(err)
	}
	list, err := r.List(ctx)
	if err != nil || list[key].Title != "更新群名" || list[key].SourceTags["wecomChatId"] != "group" {
		t.Fatal(list[key], err)
	}
	if err = r.Rename(ctx, key, card.ID, "用户任务名"); err != nil {
		t.Fatal(err)
	}
	if err = r.SetWeComChatName(ctx, card.ID, "group", "新群名"); err != nil {
		t.Fatal(err)
	}
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
	r, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	card, err = r.Lookup(ctx, key)
	if err != nil || card.Title != "用户任务名" || len(card.Tags) != 1 || card.Tags[0] != "手动标签" || card.SourceTags["wecomChatId"] != "group" || card.SourceTags["wecomGroupName"] != "新群名" {
		t.Fatal(card, err)
	}
	if err = r.ObserveChatType(ctx, card, "single"); err != nil {
		t.Fatal(err)
	}
	if err = r.SetWeComChatName(ctx, card.ID, "group", "过期结果"); err != nil {
		t.Fatal(err)
	}
	card, err = r.Lookup(ctx, key)
	if err != nil || len(card.SourceTags) != 1 || card.SourceTags["wecomSenderId"] != "group" || len(card.Tags) != 1 {
		t.Fatal(card, err)
	}
}

func TestPrivateTaskSenderIdentity(t *testing.T) {
	ctx := t.Context()
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	key := reg.WeComKey("bot", "member")
	card, err := reg.EnsureGroup(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.ObserveChatType(ctx, card, "single"); err != nil {
		t.Fatal(err)
	}
	// Old raw routes and bot-scoped routes must both identify an unresolved sender.
	const other = "other-member"
	legacy, err := reg.EnsureGroup(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.ObserveChatType(ctx, legacy, "single"); err != nil {
		t.Fatal(err)
	}
	list, err := reg.List(ctx)
	if err != nil || list[key].Title != "私聊 · member" || list[other].Title != "私聊 · "+other {
		t.Fatalf("default private titles: %q, %q (%v)", list[key].Title, list[other].Title, err)
	}
	if err := reg.Edit(ctx, key, card.ID, "", []string{"跟进"}); err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"小林", "自定义标题", "member"} {
		if title != "小林" {
			if err := reg.Rename(ctx, key, card.ID, title); err != nil {
				t.Fatal(err)
			}
		}
		if err := reg.SetWeComChatName(ctx, card.ID, "single", "小林"); err != nil {
			t.Fatal(err)
		}
		got, err := reg.Lookup(ctx, key)
		if err != nil || got.Title != title || got.SourceTags["wecomSenderName"] != "小林" || got.SourceTags["wecomSenderId"] != "member" || got.Key != key {
			t.Fatal(got, err)
		}
	}
}
