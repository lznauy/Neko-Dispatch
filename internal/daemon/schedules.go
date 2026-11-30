package daemon

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"sync"
	"time"

	"nekodispatch/cards"
	"nekodispatch/internal/execution"
	"nekodispatch/router"
	"nekodispatch/session"
	"nekodispatch/wecom"
)

// A slow turn must not block allocation of the next due conversation.
func startSchedules(ctx context.Context, workers *sync.WaitGroup, reg *cards.Registry, rt *router.Router, queue *execution.Queue, manager *channelManager) {
	run := func(ctx context.Context, e cards.Execution) (session.TurnRecord, error) {
		return rt.Submit(ctx, ctx, router.Submission{Source: cards.Dashboard, Key: e.Key, CardID: e.CardID, InputID: e.ID, Text: e.Prompt, Policy: e.Policy})
	}
	queue.Register(cards.ScheduleQueue, run, nil)
	queue.Register(cards.HandoffQueue, run, nil)
	workers.Go(func() { servePrivateDeliveries(ctx, reg, manager) })
	workers.Go(func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for ctx.Err() == nil {
			err := reg.ActivateSchedule(ctx, time.Now())
			if err == nil {
				queue.Wake()
				continue
			}
			if !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
				log.Printf("激活定时计划: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}

// Only claim work for authenticated bots. A recipient and report are pinned to the execution.
func servePrivateDeliveries(ctx context.Context, reg *cards.Registry, m *channelManager) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		m.mu.Lock()
		clients := make(map[string]*wecom.Client)
		for id, b := range m.bots {
			if !b.config.Disabled && m.conn.BotStatus(id) == "connected" {
				clients[id] = b.client
			}
		}
		m.mu.Unlock()
		for bot, client := range clients {
			id, user, body, err := reg.ClaimPrivateDelivery(ctx, bot)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				if ctx.Err() == nil {
					log.Printf("读取企微投递失败: %v", err)
				}
				continue
			}
			state, detail := "pending", ""
			if ctx.Err() == nil {
				err = client.SendReport(ctx, user, body)
				switch {
				case err == nil:
					state = "delivered"
				case errors.Is(err, wecom.ErrNotConnected): // No message was written.
				default:
					state, detail = "failed", "请核对企微收件情况后再补发："+err.Error()
				}
			}
			execution.SaveState(ctx, id, func() error { return reg.CompleteDelivery(context.Background(), id, state, detail) })
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
