package obs

import (
	"sort"
	"sync"

	"nekodispatch/session"
)

// Live is the in-memory registry of session statistics. The router registers
// a *session.Stats per chat; HTTP readers take snapshots from it. Stats already
// serialize its own fields, so Live only guards the map.
type Live struct {
	mu       sync.RWMutex
	sessions map[string]*session.Stats
	changed  chan struct{}
}

// NewLive creates an empty registry.
func NewLive() *Live {
	return &Live{sessions: make(map[string]*session.Stats)}
}

// Register adds or replaces the stats for one chat.
func (l *Live) Register(chatID string, stats *session.Stats) {
	if l == nil || stats == nil {
		return
	}
	l.mu.Lock()
	l.sessions[chatID] = stats
	l.notifyChangedLocked()
	l.mu.Unlock()
}

// Forget removes a chat from the live registry.
func (l *Live) Forget(chatID string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	if _, exists := l.sessions[chatID]; exists {
		delete(l.sessions, chatID)
		l.notifyChangedLocked()
	}
	l.mu.Unlock()
}

// ForgetSession removes a chat only if the registry still holds this session.
// A replaced process reports its exit after its successor already registered;
// an unconditional delete would evict the live one until the next message.
func (l *Live) ForgetSession(chatID string, stats *session.Stats) {
	if l == nil {
		return
	}
	l.mu.Lock()
	if current, ok := l.sessions[chatID]; ok && current == stats {
		delete(l.sessions, chatID)
		l.notifyChangedLocked()
	}
	l.mu.Unlock()
}

// watchSession lets an open detail view follow a worker created after connection.
func (l *Live) watchSession(chatID string) (*session.Stats, <-chan struct{}) {
	if l == nil {
		return nil, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.changed == nil {
		l.changed = make(chan struct{})
	}
	return l.sessions[chatID], l.changed
}

func (l *Live) notifyChangedLocked() {
	if l.changed != nil {
		close(l.changed)
		l.changed = nil
	}
}

// Stats returns the registered stats, if any.
func (l *Live) Stats(chatID string) (*session.Stats, bool) {
	if l == nil {
		return nil, false
	}
	l.mu.RLock()
	stats, ok := l.sessions[chatID]
	l.mu.RUnlock()
	return stats, ok
}

// Snapshots returns every live session snapshot, ordered by state then chat id
// so the dashboard layout stays stable between polls.
func (l *Live) Snapshots() []session.Snapshot {
	if l == nil {
		return nil
	}
	l.mu.RLock()
	type pair struct {
		chatID string
		stats  *session.Stats
	}
	pairs := make([]pair, 0, len(l.sessions))
	for chatID, stats := range l.sessions {
		pairs = append(pairs, pair{chatID: chatID, stats: stats})
	}
	l.mu.RUnlock()

	out := make([]session.Snapshot, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, p.stats.Snapshot(p.chatID))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].State != out[j].State {
			return stateRank(out[i].State) < stateRank(out[j].State)
		}
		if !out[i].LastActivity.Equal(out[j].LastActivity) {
			return out[i].LastActivity.After(out[j].LastActivity)
		}
		return out[i].ChatID < out[j].ChatID
	})
	return out
}

// Snapshot returns one live session snapshot.
func (l *Live) Snapshot(chatID string) (session.Snapshot, bool) {
	stats, ok := l.Stats(chatID)
	if !ok {
		return session.Snapshot{}, false
	}
	return stats.Snapshot(chatID), true
}

// Counts reports live and actively running sessions.
func (l *Live) Counts() (sessions int, running int) {
	for _, snap := range l.Snapshots() {
		sessions++
		if snap.State == session.StateRunning || snap.State == session.StateWaiting {
			running++
		}
	}
	return sessions, running
}

func stateRank(state session.State) int {
	switch state {
	case session.StateRunning:
		return 0
	case session.StateWaiting:
		return 1
	case session.StateStarting:
		return 2
	case session.StateIdle:
		return 3
	case session.StateDead:
		return 4
	default:
		return 5
	}
}
