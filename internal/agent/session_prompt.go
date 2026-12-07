package agent

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/dnwandana/tether-agent/internal/memory"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/skills"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// promptCacheMax limits the number of cached prompts. A long-running gateway sees many
// sessions, so the least recently used entry goes out first.
const promptCacheMax = 256

// nowPrefixFormat is the time format of the now prefix on a user message.
const nowPrefixFormat = "[now: 2006-01-02 15:04 -07] "

// PromptKey identifies one frozen system prompt. When a field changes, the prompt is
// rebuilt. Nothing else invalidates a prompt.
type PromptKey struct {
	SessionID, ModelOverride, PromptOverride string
	Compactions                              int
	// CompactedAt is the created_at of the latest compaction, in unix milliseconds. It is 0
	// when the session has no compaction or the row has no time.
	CompactedAt   int64
	MCPGeneration uint64
	// Member is true for the prompt of a member session, which has no owner memory.
	Member bool
	// Mode is the /mode value of the turn. A read-only prompt has no notes of the hidden tools.
	Mode string
}

// promptEntry is the cached prompt of one session.
type promptEntry struct {
	key      PromptKey
	prompt   string
	frozenAt time.Time
	used     uint64
}

// PromptCache holds the frozen system prompt of each session, so the prompt cache of the
// provider can hit on every turn. It is safe for concurrent use.
type PromptCache struct {
	build   func(ctx context.Context, s *sessions.Session, key PromptKey, channel string) (string, time.Time)
	mu      sync.Mutex
	entries map[string]*promptEntry
	tick    uint64
}

// NewPromptCache returns a cache that calls build to make a prompt. build returns the
// prompt and the time that its CONTEXT section shows.
func NewPromptCache(build func(ctx context.Context, s *sessions.Session, key PromptKey, channel string) (string, time.Time)) *PromptCache {
	return &PromptCache{build: build, entries: map[string]*promptEntry{}}
}

// Get returns the frozen prompt of the session and the time at which it was frozen. It
// builds the prompt only when the session has no entry or when key changed. When it replaces
// an entry that has another key, it logs one debug line "prompt rebuild" with the session id
// and the reason. The line has no prompt text.
func (c *PromptCache) Get(ctx context.Context, s *sessions.Session, key PromptKey, channel string) (prompt string, frozenAt time.Time) {
	if e, ok := c.lookup(key); ok {
		return e.prompt, e.frozenAt
	}
	// The build reads files, so it runs without the lock.
	prompt, frozenAt = c.build(ctx, s, key, channel)
	c.mu.Lock()
	// A concurrent Get can store the same key first. Keep that entry, so the two callers
	// get the same bytes.
	reason := ""
	if e, ok := c.entries[key.SessionID]; ok {
		if e.key == key {
			p, t := e.prompt, e.frozenAt
			c.mu.Unlock()
			return p, t
		}
		reason = rebuildReason(e.key, key)
	}
	c.tick++
	c.entries[key.SessionID] = &promptEntry{key: key, prompt: prompt, frozenAt: frozenAt, used: c.tick}
	c.evict()
	c.mu.Unlock()
	if reason != "" {
		slog.Default().Debug("prompt rebuild", "session", key.SessionID, "reason", reason)
	}
	return prompt, frozenAt
}

// lookup returns the entry of key.SessionID when its key is the same as key.
func (c *PromptCache) lookup(key PromptKey) (promptEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key.SessionID]
	if !ok || e.key != key {
		return promptEntry{}, false
	}
	c.tick++
	e.used = c.tick
	return *e, true
}

// rebuildReason returns the first PromptKey field that differs between old and key, in this
// order: compaction (Compactions or CompactedAt), mcp, mode, model, prompt, member.
func rebuildReason(old, key PromptKey) string {
	switch {
	case old.Compactions != key.Compactions || old.CompactedAt != key.CompactedAt:
		return "compaction"
	case old.MCPGeneration != key.MCPGeneration:
		return "mcp"
	case old.Mode != key.Mode:
		return "mode"
	case old.ModelOverride != key.ModelOverride:
		return "model"
	case old.PromptOverride != key.PromptOverride:
		return "prompt"
	case old.Member != key.Member:
		return "member"
	}
	return "key"
}

// storedMember returns key.Member of the entry of the session. It returns false when the
// session has no entry.
func (c *PromptCache) storedMember(sessionID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[sessionID]
	return ok && e.key.Member
}

// storedMode returns key.Mode of the entry of the session. It returns "" when the session
// has no entry.
func (c *PromptCache) storedMode(sessionID string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[sessionID]; ok {
		return e.key.Mode
	}
	return ""
}

// evict removes the least recently used entries above promptCacheMax. The caller holds mu.
func (c *PromptCache) evict() {
	for len(c.entries) > promptCacheMax {
		var (
			oldest string
			min    uint64
		)
		for id, e := range c.entries {
			if oldest == "" || e.used < min {
				oldest, min = id, e.used
			}
		}
		delete(c.entries, oldest)
	}
}

// Forget removes the entry of the session. Call it when the session is deleted.
func (c *PromptCache) Forget(sessionID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, sessionID)
}

// Len returns the number of cached prompts.
func (c *PromptCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// NowPrefix returns the prefix for a user message that arrives on a later calendar day
// than frozenAt, for example "[now: 2026-10-28 09:14 +07] ". It returns "" on the same
// day and when frozenAt is zero. The day is the day in the location of now.
func NowPrefix(frozenAt, now time.Time) string {
	if frozenAt.IsZero() {
		return ""
	}
	fy, fm, fd := frozenAt.In(now.Location()).Date()
	ny, nm, nd := now.Date()
	if fy == ny && fm == nm && fd == nd {
		return ""
	}
	return now.Format(nowPrefixFormat)
}

// promptNow gives the time of a prompt build. Tests set it.
var promptNow = time.Now

// SessionPrompt builds the system prompt of the session. It reads memory, the note topics,
// and the skills from disk. A session prompt override replaces the base prompt. A member
// session prompt has no memory sections and no topic list. The second result
// is the time that CONTEXT shows: the time of the latest compaction, else the session start,
// else the build time. The expiry check of the memory entries runs only
// here, so the prompt of a session keeps its bytes. Use it as the build function of NewPromptCache.
func (a *Agent) SessionPrompt(_ context.Context, s *sessions.Session, key PromptKey, channel string) (string, time.Time) {
	now := promptNow()
	today := now.Format("2006-01-02")
	shown, compacted := now, false
	if key.CompactedAt > 0 {
		shown, compacted = time.UnixMilli(key.CompactedAt), true
	} else if s != nil && !s.StartedAt.IsZero() {
		shown = s.StartedAt
	}
	shown = shown.In(now.Location())
	in := PromptInput{Base: BasePrompt(), Now: shown, Compacted: compacted, TZ: zoneName(now), WorkDir: a.workDir(), Channel: channel}
	if s != nil && strings.TrimSpace(s.PromptOverride) != "" {
		in.Base = s.PromptOverride
	}
	if a.Memory != nil && !key.Member {
		for _, f := range []struct {
			target string
			text   *string
		}{{memory.TargetRule, &in.Rules}, {memory.TargetMemory, &in.Memory}, {memory.TargetUser, &in.Profile}} {
			entries, err := a.Memory.LiveEntries(f.target, today)
			if err != nil {
				a.logger().Warn("agent: cannot read a memory file; the prompt has no entries of it", "target", f.target, "err", err.Error())
				continue
			}
			shown := make([]string, len(entries))
			limit := a.config().Memory.EntryMaxChars
			for i, e := range entries {
				shown[i] = e
				if line, blocked := tools.MemoryBlockedLineWithin(e, limit); blocked {
					shown[i] = line
					a.logger().Warn("agent: a memory entry matched the memory threat scan; the prompt has a BLOCKED line in its place",
						"target", f.target, "id", tools.MemoryEntryID(e), "findings", strings.Join(tools.MemoryThreatIDsWithin(e, limit), ", "))
				}
			}
			*f.text = strings.Join(shown, memory.Separator)
		}
	}
	var visible map[string]bool
	if a.Tools != nil {
		sets := tools.Resolve(a.config().Toolsets[channel], nil, nil)
		if key.Member {
			sets = tools.MemberToolsets(a.config().Toolsets[channel], a.config().Toolsets["member"])
		}
		var hidden []string
		if key.Mode == security.ModeReadOnly {
			hidden = a.Tools.ReadOnlyHidden()
		}
		visible, _ = a.Tools.Visible(sets, hidden)
		in.ToolNotes = DefaultToolNotes(visible)
		if note := a.secretNote(s, key.Member, visible); note != "" {
			in.ToolNotes = append(in.ToolNotes, note)
		}
	}
	// The topic list is useful only when the model can search and read a note.
	if a.Memory != nil && !key.Member && (a.Tools == nil || visible["memory"]) {
		topics, err := a.Memory.Topics()
		if err != nil {
			a.logger().Warn("agent: cannot list the memory notes; the prompt has no topic list", "err", err.Error())
		} else {
			// A topic name is prompt text, so it gets the same scan as a memory entry.
			kept := make([]string, 0, len(topics))
			for _, topic := range topics {
				ids := tools.MemoryThreatIDs(strings.ReplaceAll(topic, "-", " "))
				if len(ids) > 0 {
					a.logger().Warn("agent: a note topic matched the memory threat scan; the prompt leaves it out", "topic", topic, "findings", strings.Join(ids, ", "))
					continue
				}
				kept = append(kept, topic)
			}
			in.NoteTopics = kept
			in.MaxTopics = a.config().Memory.PromptMaxTopics
		}
	}
	// The index is useful only when the model can load a skill.
	if a.Skills != nil && (a.Tools == nil || visible["skill_view"]) {
		list, warnings, err := a.Skills.Load()
		if err != nil {
			a.logger().Warn("agent: cannot load the skills; the prompt has no skills index", "err", err.Error())
		}
		for _, w := range warnings {
			a.logger().Warn("agent: skill skipped", "path", w.Path, "reason", w.Text)
		}
		in.SkillsIndex = SkillLines(skills.Index(list))
	}
	if a.ChatInfo != nil && s != nil {
		in.ChatInfo = a.ChatInfo(s)
	}
	return BuildSystemPrompt(in), shown
}

// workDir returns Agent.WorkDir, or the working directory of the process.
func (a *Agent) workDir() string {
	if a.WorkDir != "" {
		return a.WorkDir
	}
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return wd
}

// zoneName returns the name of the local time zone, for example "Asia/Jakarta". When the
// name is not known, it returns the zone abbreviation of now.
func zoneName(now time.Time) string {
	if tz := os.Getenv("TZ"); tz != "" {
		return tz
	}
	if name := time.Local.String(); name != "" && name != "Local" {
		return name
	}
	abbr, _ := now.Zone()
	return abbr
}

// turnSystem returns the system prompt of the turn and the time at which it was frozen.
// An explicit Turn.System wins. With no prompt cache, the prompt is empty.
func (a *Agent) turnSystem(ctx context.Context, t Turn, channel string) (string, time.Time) {
	// A review run sends the system prompt of the parent, also when it is empty.
	if t.System != "" || a.Prompts == nil || turnPolicyOf(&t, t.Session).review {
		return t.System, time.Time{}
	}
	return a.Prompts.Get(ctx, t.Session, a.promptKey(ctx, t.Session, t.Member && !t.Shared, t.Mode), channel)
}

// promptKey returns the prompt key of the session from its row, the number of its
// compactions, and the MCP generation.
func (a *Agent) promptKey(ctx context.Context, s *sessions.Session, member bool, mode string) PromptKey {
	k := PromptKey{SessionID: s.ID, ModelOverride: s.ModelOverride, PromptOverride: s.PromptOverride, Member: member, Mode: mode}
	k.Compactions, k.CompactedAt = a.compactionState(ctx, s.ID)
	if a.MCPGen != nil {
		k.MCPGeneration = a.MCPGen()
	}
	return k
}

// compactionState returns the number of compactions of the session and the created_at of
// the latest one. With no database, or after a read error, it returns 0, 0.
func (a *Agent) compactionState(ctx context.Context, sessionID string) (count int, at int64) {
	if a.DB == nil {
		return 0, 0
	}
	if err := a.DB.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(created_at), 0) FROM compactions WHERE session_id = ?`, sessionID).Scan(&count, &at); err != nil {
		a.logger().Warn("agent: cannot count the compactions", "session", sessionID, "err", err.Error())
		return 0, 0
	}
	return count, at
}

// secretNote returns the bound-secrets entry for a prompt of s, or "". The entry needs the
// terminal tool, an owner prompt, a session that is not shared, and a bound secret.
func (a *Agent) secretNote(s *sessions.Session, member bool, visible map[string]bool) string {
	if !visible["terminal"] || member {
		return ""
	}
	if a.SharedSession != nil && a.SharedSession(s) {
		return ""
	}
	exec := a.config().ExecSecrets
	if len(exec) == 0 {
		return ""
	}
	bound := make(map[string][]string, len(exec))
	for name, e := range exec {
		bound[name] = e.Commands
	}
	return SecretNotes(bound)
}
