package agent

import (
	"slices"
	"sync"
	"time"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// cacheTierLimit is the most sessions that cacheTiers keeps.
const cacheTierLimit = 256

// cacheTierGap is the idle time before a user turn that moves a chat session to the
// 1-hour cache (Hermes agent/prompt_cache_lifecycle/tier.py).
const cacheTierGap = 300 * time.Second

// tierNow gives the time of a model call. Tests set it. It is apart from promptNow, so a
// test of the prompt time does not move the tier.
var tierNow = time.Now

// cacheTiers holds the cache tier of each chat session for provider.cache_ttl auto. The
// zero value is ready. It is safe for concurrent use, because sessions run in parallel in
// the gateway. A restart clears it, so each session starts on 5m again.
type cacheTiers struct {
	mu      sync.Mutex
	entries map[string]*tierEntry // made on the first TTL call
}

// tierEntry is the tier of one session.
type tierEntry struct {
	last time.Time // the time of the last model call
	long bool      // true: the session uses the 1-hour cache
}

// TTL records a model call of the session and returns its cache TTL: provider.TTL1h or "".
// Only round 1 checks the gap, so a long tool step inside a turn does not move the session.
func (c *cacheTiers) TTL(sessionID string, round int) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := tierNow()
	e := c.entries[sessionID]
	if e == nil {
		if c.entries == nil {
			c.entries = make(map[string]*tierEntry)
		}
		if len(c.entries) >= cacheTierLimit {
			c.dropOldest()
		}
		e = &tierEntry{}
		c.entries[sessionID] = e
	}
	if round == 1 && !e.long && !e.last.IsZero() && now.Sub(e.last) >= cacheTierGap {
		e.long = true
	}
	e.last = now
	if e.long {
		return provider.TTL1h
	}
	return ""
}

// Peek returns the cache TTL of the session and stores nothing.
func (c *cacheTiers) Peek(sessionID string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[sessionID]; e != nil && e.long {
		return provider.TTL1h
	}
	return ""
}

// dropOldest removes the entry with the oldest call time. The caller holds mu.
func (c *cacheTiers) dropOldest() {
	var oldID string
	var oldest time.Time
	for id, e := range c.entries {
		if oldID == "" || e.last.Before(oldest) {
			oldID, oldest = id, e.last
		}
	}
	delete(c.entries, oldID)
}

// roundCacheTTL returns the cache TTL of a model call of the turn of s at round, from
// provider.cache_ttl.
func (a *Agent) roundCacheTTL(s *sessions.Session, round int) string {
	mode := a.config().Provider.CacheTTL
	if mode == "5m" || mode == "off" {
		return ""
	}
	parentRun := s.Kind == sessions.KindReview || s.Kind == sessions.KindTidy
	if mode == "1h" {
		if !parentRun && slices.Contains(sessions.AutomaticKinds, s.Kind) {
			return ""
		}
		return provider.TTL1h
	}
	if parentRun {
		return a.Tiers.Peek(s.ParentID)
	}
	if slices.Contains(sessions.AutomaticKinds, s.Kind) {
		return ""
	}
	return a.Tiers.TTL(s.ID, round)
}
