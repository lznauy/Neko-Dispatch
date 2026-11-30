package router

import (
	"log"
	"time"
	"nekodispatch/session"
)

// defaultIdleTimeout 是会话空闲多久后回收子进程。
const defaultIdleTimeout = 10 * time.Minute

// defaultIdleSweep 是空闲扫描的间隔。
const defaultIdleSweep = time.Minute

// idleTimeout reports the configured idle window; 0 disables reaping.
func (r *Router) idleTimeout() time.Duration {
	switch {
	case r.opts.IdleTimeout < 0:
		return 0
	case r.opts.IdleTimeout == 0:
		return defaultIdleTimeout
	default:
		return r.opts.IdleTimeout
	}
}

// StartIdleReaper 启动后台回收：空闲超过 IdleTimeout 的会话会被关闭并从
// 路由表移除。session_id 映射保留在磁盘上，因此下一条消息到来时会以
// --resume 拉起新进程，接着原来的对话继续。
func (r *Router) StartIdleReaper() {
	if r.idleTimeout() == 0 {
		return
	}
	r.mu.Lock()
	if r.idleStop != nil {
		r.mu.Unlock()
		return
	}
	stop := make(chan struct{})
	r.idleStop = stop
	r.mu.Unlock()

	sweep := r.opts.IdleSweep
	if sweep <= 0 {
		sweep = defaultIdleSweep
	}
	go func() {
		ticker := time.NewTicker(sweep)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if n := r.reapIdle(r.now()); n > 0 {
					log.Printf("[router] reaped %d idle session(s), %d active", n, r.Count())
				}
			}
		}
	}()
}

// reapIdle 关闭空闲超时的会话并返回回收数量。
//
// 只回收真正空闲的会话：正在运行（running/waiting）的一律跳过，无论它已经
// 存在多久；判断依据取 lastUsed 与 Stats 最后活动时间的较晚者，避免一轮很长
// 的对话在到达 result 帧之前被误杀。
func (r *Router) reapIdle(now time.Time) int {
	timeout := r.idleTimeout()
	if timeout == 0 {
		return 0
	}
	type victim struct {
		chatID string
		e      *entry
	}
	var idle []victim
	r.mu.Lock()
	for chatID, e := range r.sessions {
		if e.sess == nil || r.submissions[chatID] > 0 {
			continue
		}
		stats := e.sess.Stats()
		// Only an in-flight turn keeps a process alive. A "starting" session is
		// reapable on purpose: a subprocess that never produced an init frame is
		// exactly the kind that leaks.
		switch stats.State() {
		case session.StateRunning, session.StateWaiting:
			continue
		}
		last := e.lastUsed
		// Stats activity only counts once the process actually handled a
		// message: a freshly started subprocess sets lastActivity at launch,
		// which would otherwise keep an unused session alive forever.
		if activity := stats.LastActivity(); activity.After(last) && activity.After(stats.StartedAt()) {
			last = activity
		}
		if now.Sub(last) >= timeout {
			idle = append(idle, victim{chatID: chatID, e: e})
		}
	}
	for _, v := range idle {
		delete(r.sessions, v.chatID)
	}
	r.mu.Unlock()

	for _, v := range idle {
		v.e.sess.Close()
		idleFor := now.Sub(v.e.lastUsed).Truncate(time.Second)
		log.Printf("[router] session %s idle for %s, process stopped (resumes on next message)",
			v.chatID, idleFor)
		// A reaped process exits "expected" and would otherwise look like a
		// normal shutdown; record why it went away.
		r.emit("session_reaped", v.chatID, "idle "+idleFor.String())
	}
	return len(idle)
}
