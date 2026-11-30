// Package execution completes persisted Agent turns without replaying their side effects.
package execution

import (
	"context"
	"log"
	"time"
	"nekodispatch/cards"
	"nekodispatch/session"
)

func Run(ctx context.Context, registry *cards.Registry, e cards.Execution, run func(context.Context, cards.Execution) (session.TurnRecord, error)) bool {
	var rec session.TurnRecord
	policy, err := registry.ExecutionPolicy(ctx, e.ID)
	if ctx.Err() != nil {
		// No Agent has received this input. A pending reservation survives a
		// clean stop, while an abrupt exit still uses conservative recovery.
		SaveState(ctx, e.ID, func() error { return registry.ReleaseExecution(context.Background(), e.ID) })
		return false
	}
	if err == nil {
		e.Policy = policy
		rec, err = run(ctx, e)
	}
	status, body := "completed", rec.ResultText
	switch {
	case ctx.Err() != nil && err != nil:
		status, body = "interrupted", "服务中断，执行结果待核实"
	case err != nil:
		status, body = "failed", err.Error()
	case rec.IsError:
		status = "failed"
		if body == "" {
			body = rec.Error
		}
	}
	return SaveState(ctx, e.ID, func() error { return registry.CompleteExecution(context.Background(), e.ID, status, body, rec.ID) })
}

// Retry only the local state write. Neither an Agent turn nor a callback may
// be repeated to recover from a transient database failure.
func SaveState(ctx context.Context, id string, save func() error) bool {
	for {
		if err := save(); err == nil {
			return true
		} else {
			log.Printf("保存执行 %s 的状态失败: %v", id, err)
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Second):
		}
	}
}
