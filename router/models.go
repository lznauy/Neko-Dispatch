package router

import (
	"context"
	"errors"
	"time"

	"nekodispatch/cards"
	"nekodispatch/session"
)

func (r *Router) ChangeModel(lifetime, ctx context.Context, key, id, preference string) error {
	_, err := r.ChangeModelSelection(lifetime, ctx, key, id, &preference, nil)
	return err
}

func (r *Router) ChangeModelSelection(lifetime, ctx context.Context, key, id string, model, effort *string) (cards.ConversationModel, error) {
	if model == nil && effort == nil {
		return cards.ConversationModel{}, errors.New("缺少有效的任务或模型标识")
	}
	var normalizedEffort string
	if effort != nil {
		var ok bool
		normalizedEffort, ok = session.NormalizeReasoningEffort(*effort)
		if !ok {
			return cards.ConversationModel{}, errors.New("不支持的思考强度")
		}
	}
	// Image preparation and foreground requests can own this route before
	// the worker exposes a running turn. Refuse a switch in that window too.
	r.mu.Lock()
	if r.submissions[key] > 0 {
		r.mu.Unlock()
		return cards.ConversationModel{}, errors.New("本轮结束且队列清空后可切换模型")
	}
	r.submissions[key]++
	r.mu.Unlock()
	defer r.releaseInput(key)

	var currentPref cards.ConversationModel
	var handoff cards.HandoffConversation
	var native cards.RolePolicy
	if reg := r.opts.Cards; reg != nil {
		var err error
		handoff, err = reg.HandoffConversation(ctx, key, id)
		if err != nil {
			return cards.ConversationModel{}, err
		}
		native, err = reg.ConversationRolePackage(ctx, key, id)
		if err != nil {
			return cards.ConversationModel{}, err
		}
		if model != nil {
			if native.Model != "" {
				return cards.ConversationModel{}, errors.New("该对话使用原生角色指定的模型偏好")
			}
			if handoff.Model != "" {
				return cards.ConversationModel{}, errors.New("该交接对话使用接手角色指定的模型")
			}
		}
		if handoff.Waiting() {
			return cards.ConversationModel{}, errors.New("交接执行结束后可继续对话")
		}
		currentPref, err = reg.ConversationModelPreference(ctx, key, id)
		if err != nil {
			return cards.ConversationModel{}, err
		}
	}

	nextPref := currentPref
	var targetEffort *string
	if model != nil {
		nextPref.Model = *model
		if effort == nil {
			// Switching models resets reasoning effort to the target model's
			// configured default on the NekoCode side (wire "").
			nextPref.ReasoningEffort = ""
			reset := ""
			targetEffort = &reset
		}
	}
	if effort != nil {
		nextPref.ReasoningEffort = normalizedEffort
		targetEffort = &normalizedEffort
	}

	worker, err := r.openSession(lifetime, key, id, false, "")
	if err != nil {
		return cards.ConversationModel{}, err
	}
	err = worker.ChangeModelSelection(ctx, model, targetEffort, func() error {
		r.mu.Lock()
		defer r.mu.Unlock()
		entry := r.sessions[key]
		if entry == nil || entry.sess != worker {
			return errors.New("会话已变更，请重试")
		}
		if r.opts.Cards == nil {
			return nil
		}
		return r.opts.Cards.SetConversationModelPreference(ctx, key, id, nextPref)
	})
	if err != nil {
		return cards.ConversationModel{}, err
	}
	return nextPref, nil
}

// Catalog requests from several panels share a short-lived, read-only snapshot.
func (r *Router) Models(ctx context.Context) (session.ModelCatalog, error) {
	r.catalogMu.Lock()
	defer r.catalogMu.Unlock()
	if time.Since(r.catalogAt) < 15*time.Second {
		return r.catalog, nil
	}
	catalog, err := session.DiscoverModels(ctx, r.opts.Session.Bin)
	if err == nil {
		r.catalog = catalog
		r.catalogAt = time.Now()
	}
	return catalog, err
}
