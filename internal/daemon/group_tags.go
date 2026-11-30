package daemon

import (
	"context"
	"errors"
	"log"
	"time"

	"nekodispatch/cards"
	"nekodispatch/wecom"
)

// Chat name discovery runs independently of message delivery. A periodic pass also
// covers existing tasks after restart and groups that entered the directory late.
func syncWeComChatNames(ctx context.Context, registry *cards.Registry, botID string, lookup wecom.ChatLookup, wake <-chan struct{}, report func(string)) {
	const refresh = 10 * time.Minute
	const minInterval = 30 * time.Second
	retryDelay := minInterval
	timer := time.NewTimer(0)
	defer timer.Stop()
	var nextLookup time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-wake:
			if wait := time.Until(nextLookup); wait > 0 {
				timer.Reset(wait)
				continue
			}
		}
		summary, err := refreshChatNames(ctx, registry, botID, lookup)
		// Messages can request a fresh lookup even while idle retries back off.
		nextLookup = time.Time{}
		if err != nil || summary.total > 0 {
			nextLookup = time.Now().Add(minInterval)
		}
		delay := refresh
		issue := ""
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			issue = "会话名称同步暂时失败，将自动重试"
			if errors.Is(err, wecom.ErrDirectoryUnauthorized) {
				issue = "会话名称查询未获授权（850002），请检查机器人的消息权限"
			}
			if errors.Is(err, wecom.ErrContactsUnauthorized) {
				issue = "部分私聊仅能显示发起人 ID，企微通讯录查询未获授权（850002）"
			}
			delay = retryDelay
			retryDelay = min(2*retryDelay, refresh)
			log.Printf("企微 %s 会话名称同步失败，计划 %s 后重试：%v", botID, delay, err)
		} else {
			retryDelay = minInterval
			if summary.matched < summary.total {
				issue = "部分会话的名称尚未匹配"
			}
		}
		report(issue)
		timer.Reset(delay)
	}
}

type chatMatches struct{ total, matched int }

func refreshChatNames(ctx context.Context, registry *cards.Registry, botID string, lookup wecom.ChatLookup) (chatMatches, error) {
	chats, err := registry.WeComChatCards(ctx, botID)
	summary := chatMatches{total: len(chats)}
	if err != nil || len(chats) == 0 {
		return summary, err
	}
	var unresolved []string
	for _, c := range chats {
		if c.ChatType == "single" && c.SourceTags["wecomSenderName"] == "" {
			unresolved = append(unresolved, c.Target)
		}
	}
	names, lookupErr := lookup(ctx, unresolved)
	for _, c := range chats {
		if name := names[wecom.ChatRef{Type: c.ChatType, ID: c.Target}]; name != "" {
			summary.matched++
			if err := registry.SetWeComChatName(ctx, c.ID, c.ChatType, name); err != nil {
				return summary, errors.Join(lookupErr, err)
			}
		} else if c.SourceTags["wecomSenderName"] != "" || c.SourceTags["wecomGroupName"] != "" {
			summary.matched++
		}
	}
	return summary, lookupErr
}
