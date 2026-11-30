package execution

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"slices"
	"sync"
	"time"

	"nekodispatch/cards"
	"nekodispatch/session"
)

const DefaultConcurrency = 4

type Runner func(context.Context, cards.Execution) (session.TurnRecord, error)

type handler struct {
	run       Runner
	completed func(cards.Execution)
}

// Queue limits active persisted turns across all registered sources. The
// database owns ordering and reservations; wakeups never carry business data.
type Queue struct {
	registry  *cards.Registry
	mu        sync.RWMutex
	handlers  map[string]handler
	instances []string
	wake      chan struct{}
}

func NewQueue(reg *cards.Registry) *Queue {
	return &Queue{registry: reg, handlers: make(map[string]handler), wake: make(chan struct{}, 1)}
}

func (q *Queue) Register(instance string, run Runner, completed func(cards.Execution)) {
	q.mu.Lock()
	if _, exists := q.handlers[instance]; !exists {
		q.instances = append(slices.Clone(q.instances), instance)
	}
	q.handlers[instance] = handler{run, completed}
	q.mu.Unlock()
	q.Wake()
}

func (q *Queue) Wake() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *Queue) Start(ctx context.Context, limit int) func() {
	var workers sync.WaitGroup
	for range limit {
		workers.Go(func() { q.work(ctx) })
	}
	return workers.Wait
}

func (q *Queue) work(ctx context.Context) {
	for ctx.Err() == nil {
		q.mu.RLock()
		instances := q.instances
		q.mu.RUnlock()
		e, err := q.registry.ClaimReady(ctx, instances)
		if err == nil {
			q.Wake() // let another worker claim the next independent conversation
			q.mu.RLock()
			h := q.handlers[e.Instance]
			q.mu.RUnlock()
			if Run(ctx, q.registry, e, h.run) && h.completed != nil {
				h.completed(e)
			}
			continue
		}
		var retry <-chan time.Time
		if !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
			log.Printf("读取执行队列: %v", err)
			retry = time.After(time.Second)
		}
		select {
		case <-ctx.Done():
			return
		case <-q.wake:
		case <-retry:
		}
	}
}
