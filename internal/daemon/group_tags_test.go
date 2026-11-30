package daemon

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"nekodispatch/cards"
	"nekodispatch/wecom"
)

func TestGroupNameSyncRecoversAfterAuthorization(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		registry, err := cards.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer registry.Close()
		card, err := registry.EnsureGroup(ctx, registry.WeComKey("bot", "group"))
		if err != nil {
			t.Fatal(err)
		}
		if err := registry.ObserveChatType(ctx, card, "group"); err != nil {
			t.Fatal(err)
		}

		wake := make(chan struct{}, 1)
		done := make(chan struct{})
		var calls int // Only accessed by the worker.
		reports := make(chan string, 8)
		lookup := func(context.Context, []string) (map[wecom.ChatRef]string, error) {
			calls++
			if calls <= 2 {
				return nil, wecom.ErrDirectoryUnauthorized
			}
			return map[wecom.ChatRef]string{{Type: "group", ID: "group"}: "技术群"}, nil
		}
		go func() {
			defer close(done)
			syncWeComChatNames(ctx, registry, "bot", lookup, wake, func(s string) { reports <- s })
		}()
		defer func() { cancel(); <-done }()
		synctest.Wait()
		checkReport := func(expectIssue bool) {
			t.Helper()
			select {
			case issue := <-reports:
				if (issue != "") != expectIssue {
					t.Fatalf("unexpected sync status %q", issue)
				}
			default:
				t.Fatal("expected group directory lookup")
			}
		}
		checkReport(true)
		time.Sleep(30 * time.Second)
		synctest.Wait()
		checkReport(true)
		// The next background retry is a minute away, but the newly authorized
		// connection should recover sooner if the group is active.
		time.Sleep(5 * time.Second)
		for range 3 {
			wake <- struct{}{}
			synctest.Wait()
		}
		time.Sleep(24 * time.Second)
		synctest.Wait()
		if len(reports) != 0 {
			t.Fatal("group activity bypassed rate limit")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		checkReport(false)
		got, err := registry.Lookup(ctx, card.Key)
		if err != nil || got.SourceTags["wecomGroupName"] != "技术群" {
			t.Fatal("activity did not recover and persist the group name", got.SourceTags, err)
		}
	})
}
