package mcp

import (
	"context"
	"fmt"
	"time"

	"github.com/dnwandana/tether-agent/internal/tools"
)

// acquire returns a live connection of st and counts one call in flight. It dials when
// the server is cold, with backoff, as many times as the tries of the server entry.
func (m *Manager) acquire(ctx context.Context, st *serverState) (conn, error) {
	if c, err := m.take(st); c != nil || err != nil {
		return c, err
	}
	st.dialMu.Lock()
	defer st.dialMu.Unlock()
	if c, err := m.take(st); c != nil || err != nil {
		return c, err
	}
	var last error
	tries := st.dialTries()
	for try := 1; try <= tries; try++ {
		if try > 1 {
			if err := m.wait(ctx, backoffBase<<(try-2)); err != nil {
				return nil, err
			}
		}
		c, err := m.dialer()(ctx, st.name, st.config())
		if err == nil {
			m.refreshList(ctx, st, c)
			st.mu.Lock()
			st.conn, st.lastUsed = c, m.now()
			st.use(c)
			st.mu.Unlock()
			m.logger().Info("mcp: server started", "server", st.name, "tries", try)
			return c, nil
		}
		last = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		m.logger().Warn("mcp: cannot start the server", "server", st.name, "try", try, "err", err.Error())
	}
	err := fmt.Errorf("%w: MCP server %s is not reachable after %d tries: %v", tools.ErrToolError, st.name, tries, last)
	st.noteErr(err, m.now())
	return nil, err
}

// take returns the live connection of st and counts one call in flight, or nil.
func (m *Manager) take(st *serverState) (conn, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.disabled {
		return nil, fmt.Errorf("%w: MCP server %s is disabled", tools.ErrToolError, st.name)
	}
	if st.conn == nil {
		return nil, nil
	}
	st.use(st.conn)
	st.lastUsed = m.now()
	return st.conn, nil
}

// use counts one call in flight on c. The caller holds st.mu.
func (st *serverState) use(c conn) {
	if st.inflight == nil {
		st.inflight = map[conn]int{}
	}
	st.inflight[c]++
}

// release ends one call in flight on c. When dead is true, c is no longer the live
// connection of st, so the next call dials again. Other calls can still use c, so a dead
// connection closes only when its last call ends.
func (m *Manager) release(st *serverState, c conn, dead bool) {
	st.mu.Lock()
	st.lastUsed = m.now()
	if dead {
		if st.conn == c {
			st.conn = nil
		}
		if st.dead == nil {
			st.dead = map[conn]bool{}
		}
		st.dead[c] = true
	}
	st.inflight[c]--
	last := st.inflight[c] <= 0
	closeNow := last && st.dead[c]
	if last {
		delete(st.inflight, c)
		delete(st.dead, c)
	}
	st.mu.Unlock()
	if closeNow {
		m.closeLater(c)
	}
}

// ReapIdle stops each server that is not always_on and had no call for its
// idle_stop_minutes (default 10). The app calls it each minute.
func (m *Manager) ReapIdle() {
	now := m.now()
	for _, st := range m.states() {
		st.mu.Lock()
		idle := time.Duration(st.cfg.IdleStopMinutes) * time.Minute
		if idle <= 0 {
			idle = defaultIdleStop
		}
		var c conn
		if st.conn != nil && !st.cfg.AlwaysOn && st.inflight[st.conn] == 0 && now.Sub(st.lastUsed) >= idle {
			c, st.conn = st.conn, nil
		}
		st.mu.Unlock()
		if c != nil {
			m.logger().Info("mcp: idle server stopped", "server", st.name)
			m.closeLater(c)
		}
	}
}

// closeLater closes c in its own goroutine, because a stdio server can take some seconds
// to stop. Close waits for it.
func (m *Manager) closeLater(c conn) {
	m.closing.Go(func() {
		if err := c.Close(); err != nil {
			m.logger().Warn("mcp: close", "err", err.Error())
		}
	})
}
