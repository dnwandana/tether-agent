package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// The reconnect limits: maxDialTries is the number of dial tries of a cold call when
// the server entry gives 0. The call waits backoffBase × 2ⁿ between the tries.
const (
	maxDialTries = 5
	backoffBase  = 500 * time.Millisecond
)

// ErrServerList means that ReloadReport cannot read the server entries. The reload
// changes nothing.
var ErrServerList = errors.New("mcp: cannot read the server list")

// defaultIdleStop is the idle time of a server entry with no idle_stop_minutes.
const defaultIdleStop = 10 * time.Minute

// conn is one live connection to an MCP server. *Client implements it.
type conn interface {
	ListTools(ctx context.Context) ([]ToolDef, error)
	Call(ctx context.Context, tool string, args json.RawMessage) (string, error)
	Close() error
}

// Manager starts the MCP servers on demand and stops them when they are idle.
// At startup it registers the tools from the cached tool lists, so no server process
// starts. The first call to a tool of a server starts the server. It is safe for
// concurrent use.
type Manager struct {
	// Servers holds the server entries by name. Only the enabled entries are used.
	Servers map[string]config.MCPServer
	// CacheDir holds one tool list file per server: <data dir>/cache/mcp-tools.
	CacheDir string
	// Now returns the current time. Nil uses time.Now.
	Now func() time.Time
	Log *slog.Logger
	// BaseEnv and DotEnv make the environment of a stdio server (see Dial). A nil
	// BaseEnv uses os.Environ().
	BaseEnv []string
	DotEnv  map[string]string
	// EnvStore holds the live .env values. When it is set, a dial reads it in place of DotEnv,
	// so a value that the owner saves reaches the next start of a server.
	EnvStore *security.DotEnvStore
	// LoadServers reads the server entries again for Reload. Nil keeps Servers.
	LoadServers func() (map[string]config.MCPServer, error)

	// dial and sleep are test seams. Nil uses Dial and a timer.
	dial  func(ctx context.Context, name string, s config.MCPServer) (conn, error)
	sleep func(ctx context.Context, d time.Duration) error

	gen atomic.Uint64
	// reloadMu makes sure that one Init or Reload runs at a time.
	reloadMu sync.Mutex

	mu      sync.Mutex
	servers map[string]*serverState
	// closing counts the connections that close in the background.
	closing sync.WaitGroup
}

// serverState is the run state of one server.
type serverState struct {
	name string
	// dialMu makes sure that one dial runs at a time.
	dialMu sync.Mutex

	mu       sync.Mutex
	cfg      config.MCPServer
	disabled bool
	conn     conn
	// inflight counts the calls in flight on each connection. dead holds the connections
	// that a call found dead. A dead connection closes when its last call ends.
	inflight map[conn]int
	dead     map[conn]bool
	lastUsed time.Time
	// defs is the latest known tool list. registered holds the names of the tools of defs
	// that are in the registry.
	defs       []ToolDef
	registered map[string]bool
	// filtered holds the raw names of the tools that the filter hides.
	filtered map[string]bool
	// lastErr and lastErrAt are the text and the time of the last error. A success does
	// not clear them.
	lastErr   string
	lastErrAt time.Time
}

// noteErr records err as the last error of st at the time at. A nil err does nothing.
func (st *serverState) noteErr(err error, at time.Time) {
	if err == nil {
		return
	}
	st.mu.Lock()
	st.lastErr, st.lastErrAt = err.Error(), at
	st.mu.Unlock()
}

// Init loads the tool list of each enabled server and registers one tool per entry in
// reg. A server with a cache file starts no process. A server with no cache
// file is started once to list its tools, and then stopped. An always_on server is
// started and stays connected. A server that fails does not stop the others: Init logs
// the failure and returns all failures joined.
func (m *Manager) Init(ctx context.Context, reg *tools.Registry) error {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	m.mu.Lock()
	m.servers = map[string]*serverState{}
	for name, s := range m.Servers {
		if s.Enabled {
			m.servers[name] = &serverState{name: name, cfg: s, registered: map[string]bool{}}
		}
	}
	states := m.sortedStates()
	m.mu.Unlock()

	errs := make([]error, len(states))
	var wg sync.WaitGroup
	for i, st := range states {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = m.initServer(ctx, st)
		}()
	}
	wg.Wait()
	m.apply(reg)
	return errors.Join(errs...)
}

// initServer loads the tool list of one server from the cache, or from the server.
func (m *Manager) initServer(ctx context.Context, st *serverState) error {
	defs, cacheErr := m.readCache(st.name)
	st.mu.Lock()
	st.defs = defs
	alwaysOn := st.cfg.AlwaysOn
	st.mu.Unlock()
	if cacheErr == nil && !alwaysOn {
		return nil
	}
	if cacheErr != nil && !errors.Is(cacheErr, os.ErrNotExist) {
		m.logger().Warn("mcp: the tool cache is not valid; the server is listed again", "server", st.name, "err", cacheErr.Error())
	}
	st.dialMu.Lock()
	defer st.dialMu.Unlock()
	c, err := m.dialer()(ctx, st.name, st.config())
	if err != nil {
		m.logger().Warn("mcp: cannot start the server", "server", st.name, "err", err.Error())
		st.noteErr(err, m.now())
		return err
	}
	m.refreshList(ctx, st, c)
	if alwaysOn {
		st.mu.Lock()
		st.conn, st.lastUsed = c, m.now()
		st.mu.Unlock()
		return nil
	}
	m.closeLater(c)
	return nil
}

// apply makes the MCP tools in reg match the tool lists of the enabled servers, in one
// registry change: it removes each tool of m from reg, and it adds one tool for each entry
// of an enabled server. A tool whose name is already in reg is skipped with a warning. It
// returns the count of MCP tools in reg, the skipped names, the count of tools that the
// filter hides, and the filter warnings.
func (m *Manager) apply(reg *tools.Registry) applyResult {
	var skipped []string
	var res applyResult
	var remove []string
	for _, t := range reg.All() {
		if mt, ok := t.(*mcpTool); ok && mt.m == m {
			remove = append(remove, mt.name)
		}
	}
	var add []tools.Tool
	owner := map[string]*serverState{}
	for _, st := range m.states() {
		st.mu.Lock()
		st.registered = map[string]bool{}
		st.filtered = map[string]bool{}
		if !st.disabled {
			kept, hidden, warns := CheckFilter(st.cfg, st.defs)
			keptSet := map[string]bool{}
			for _, d := range kept {
				keptSet[d.Name] = true
			}
			for _, d := range st.defs {
				if !keptSet[d.Name] {
					st.filtered[d.Name] = true
				}
			}
			if len(st.cfg.Tools.Include) > 0 || len(st.cfg.Tools.Exclude) > 0 {
				if res.hidden == nil {
					res.hidden = map[string]int{}
				}
				res.hidden[st.name] = hidden
			}
			for _, w := range warns {
				m.logger().Warn("mcp: tools config", "server", st.name, "warning", w)
				res.warnings = append(res.warnings, st.name+": "+w)
			}
			hash := ConfigHash(st.cfg)
			for _, d := range kept {
				name := ToolName(st.name, d.Name)
				if owner[name] != nil {
					skipped = append(skipped, name)
					m.logger().Warn("mcp: a tool with this name exists already; the MCP tool is skipped", "server", st.name, "tool", d.Name, "name", name)
					continue
				}
				owner[name] = st
				class, src, ignored := ClassOf(st.name, d, st.cfg.Tools.Class)
				if ignored {
					w := fmt.Sprintf("tools.class entry %q is ignored, because the tool is human-only", d.Name)
					m.logger().Warn("mcp: tools config", "server", st.name, "warning", w)
					res.warnings = append(res.warnings, st.name+": "+w)
				}
				add = append(add, &mcpTool{m: m, server: st.name, tool: d.Name, name: name, def: d, parallel: st.cfg.SupportsParallelToolCalls, class: class, hash: hash,
					urlRead:  class == ClassRead && src != SourceConfig && hasURLParam(d.InputSchema),
					hintRead: class == ClassRead && src == SourceHint})
			}
			if h := HintTools(st.name, kept, st.cfg.Tools.Class); len(h) > 0 {
				if res.hints == nil {
					res.hints = map[string][]string{}
				}
				res.hints[st.name] = h
			}
		}
		st.mu.Unlock()
	}
	clash := reg.Replace(remove, add)
	for _, name := range clash {
		m.logger().Warn("mcp: a tool with this name exists already; the MCP tool is skipped", "server", owner[name].name, "name", name)
		delete(owner, name)
	}
	for name, st := range owner {
		st.mu.Lock()
		st.registered[name] = true
		st.mu.Unlock()
	}
	res.count, res.skipped = len(owner), append(skipped, clash...)
	return res
}

// applyResult is the result of apply.
type applyResult struct {
	count    int
	skipped  []string
	hidden   map[string]int
	warnings []string
	hints    map[string][]string
}

// finalClass returns the class of the tool d of a server. A human-only rule wins. Then
// Classify gives the class. A human-only result stays. Else an override entry sets the
// class. ignored is true when an override entry exists for a human-only tool.
func finalClass(server string, d ToolDef, override map[string]string) (c Class, ignored bool) {
	c, _, ignored = ClassOf(server, d, override)
	return c, ignored
}

// ClassOf returns the class of the tool d of a server, the rule that gave the class, and
// whether an override entry exists for a human-only tool.
func ClassOf(server string, d ToolDef, override map[string]string) (c Class, src ClassSource, ignored bool) {
	if security.IsHumanOnlyMCP(server, d.Name) {
		c, src = ClassHumanOnly, SourceHumanOnly
	} else {
		c, src = classify(d.Name, server, d.ReadOnly, d.Destructive)
	}
	v, has := override[d.Name]
	if c == ClassHumanOnly {
		return c, src, has
	}
	if has {
		return Class(v), SourceConfig, false
	}
	return c, src, false
}

// HintTools returns the sorted names of the tools of defs that are read-class only from the
// read-only hint of the server. The result is nil when no tool has that source.
func HintTools(server string, defs []ToolDef, override map[string]string) []string {
	var out []string
	for _, d := range defs {
		if _, src, _ := ClassOf(server, d, override); src == SourceHint {
			out = append(out, d.Name)
		}
	}
	slices.Sort(out)
	return out
}

// ToolName returns the registry name of an MCP tool: mcp_<server>_<tool>. A character
// that a provider does not accept in a tool name becomes "_" (see config.MCPSafeName).
func ToolName(server, tool string) string {
	return tools.MCPPrefix + config.MCPSafeName(server) + "_" + config.MCPSafeName(tool)
}

// mayHaveRunText is the error text for a call that may have reached the server.
func mayHaveRunText(server, tool string) string {
	return "The " + ToolName(server, tool) + " call may have run. Do not send it again. Check the result first, or tell the owner."
}

// call runs one tool call. A cold server starts first. A call that did not run because the
// connection is dead dials again and tries one more time. A call that is not read never
// goes again when it may have run.
func (m *Manager) call(ctx context.Context, server, tool string, class Class, args json.RawMessage) (out string, err error) {
	st := m.state(server)
	if st == nil {
		return "", fmt.Errorf("MCP server %s is not configured", server)
	}
	defer func() {
		if err != nil && ctx.Err() == nil {
			st.noteErr(err, m.now())
		}
	}()
	for attempt := 0; ; attempt++ {
		c, err := m.acquire(ctx, st)
		if err != nil {
			return "", err
		}
		out, err = c.Call(ctx, tool, args)
		f := faultNone
		if err != nil && ctx.Err() == nil {
			f = callFault(server, tool, class, err)
		}
		m.release(st, c, f == faultNotRun || f == faultBroken)
		if f == faultNone || f == faultOther {
			return out, err
		}
		retry := attempt == 0 && (f == faultNotRun || (f == faultBroken && class == ClassRead))
		if !retry {
			if class != ClassRead && (f == faultBroken || f == faultTimeout) {
				return "", fmt.Errorf("%w: %s", tools.ErrToolError, mayHaveRunText(server, tool))
			}
			return out, err
		}
		m.logger().Warn("mcp: the connection is dead; the server is started again", "server", server, "err", err.Error())
	}
}

// refreshList lists the tools on a new connection. When the list changed, it updates the
// cache. The registry keeps the old list until the next /reload-mcp or start, so
// the tool list does not change in the middle of a conversation.
func (m *Manager) refreshList(ctx context.Context, st *serverState, c conn) {
	defs, err := c.ListTools(ctx)
	if err != nil {
		m.logger().Warn("mcp: cannot list the tools", "server", st.name, "err", err.Error())
		return
	}
	st.mu.Lock()
	same := sameDefs(st.defs, defs)
	first := st.defs == nil
	st.defs = defs
	st.mu.Unlock()
	if same && !first {
		return
	}
	if err := m.writeCache(st.name, defs); err != nil {
		m.logger().Warn("mcp: cannot write the tool cache", "server", st.name, "err", err.Error())
		return
	}
	if !first {
		m.logger().Info("mcp: the tool list changed; /reload-mcp or the next start applies the new list", "server", st.name, "tools", len(defs))
	}
}

// ReloadResult is the result of ReloadReport.
type ReloadResult struct {
	// Reloaded holds the servers that were enabled before and after the reload. Added holds
	// the servers that are enabled only after it, and Removed the servers that were enabled
	// only before it. Each list is sorted.
	Reloaded, Added, Removed []string
	// Servers is the count of enabled servers. Tools is the count of MCP tools in the registry.
	Servers, Tools int
	// Skipped holds the MCP tool names that are not in the registry, because a different
	// tool has the name.
	Skipped []string
	// Hidden holds the count of tools that tools.include and tools.exclude hide, for each
	// enabled server that has one of the two lists. It is nil when no server has a filter.
	Hidden map[string]int
	// Warnings holds the filter entries that match no tool and the ignored class overrides.
	// Each warning starts with "<server>: ".
	Warnings []string
	// HintTools holds, for each enabled server, the raw names of the tools that are read-class
	// only from the read-only hint of the server, sorted. It is nil when no server has such a tool.
	HintTools map[string][]string
}

// ReloadReport reads the server entries again (LoadServers), stops all servers, and lists
// the tools of each enabled server again. It updates the caches, and it starts the
// always_on servers. Then it changes reg in one step: it adds the new tools, it updates the
// changed tools, and it removes the tools of removed or disabled servers. A server that
// does not start keeps its last known tools. ReloadReport increments Generation, so each
// session builds its system prompt again. When LoadServers fails, ReloadReport changes
// nothing and returns an error that wraps ErrServerList.
//
// A turn that runs keeps its tool list until it ends. A call of that turn to a removed tool
// returns an error.
func (m *Manager) ReloadReport(ctx context.Context, reg *tools.Registry) (ReloadResult, error) {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	var res ReloadResult
	if m.LoadServers != nil {
		servers, err := m.LoadServers()
		if err != nil {
			return res, fmt.Errorf("%w: %w", ErrServerList, err)
		}
		m.mu.Lock()
		m.Servers = servers
		m.mu.Unlock()
	}
	defer m.gen.Add(1)
	before := m.enabled()
	m.stopAll()

	m.mu.Lock()
	if m.servers == nil {
		m.servers = map[string]*serverState{}
	}
	var active []*serverState
	for name, st := range m.servers {
		s, ok := m.Servers[name]
		st.mu.Lock()
		st.disabled = !ok || !s.Enabled
		if ok {
			st.cfg = s
		}
		st.mu.Unlock()
		if ok && s.Enabled {
			active = append(active, st)
		}
	}
	for name, s := range m.Servers {
		if _, ok := m.servers[name]; !ok && s.Enabled {
			st := &serverState{name: name, cfg: s, registered: map[string]bool{}}
			m.servers[name] = st
			active = append(active, st)
		}
	}
	m.mu.Unlock()

	errs := make([]error, len(active))
	var wg sync.WaitGroup
	for i, st := range active {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = m.relist(ctx, st)
		}()
	}
	wg.Wait()
	ar := m.apply(reg)
	res.Tools, res.Skipped, res.Hidden, res.Warnings = ar.count, ar.skipped, ar.hidden, ar.warnings
	res.HintTools = ar.hints

	after := m.enabled()
	res.Servers = len(after)
	for _, name := range slices.Sorted(maps.Keys(after)) {
		if before[name] {
			res.Reloaded = append(res.Reloaded, name)
		} else {
			res.Added = append(res.Added, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(before)) {
		if !after[name] {
			res.Removed = append(res.Removed, name)
		}
	}
	return res, errors.Join(errs...)
}

// enabled returns the names of the servers that are not disabled.
func (m *Manager) enabled() map[string]bool {
	out := map[string]bool{}
	for _, st := range m.states() {
		st.mu.Lock()
		if !st.disabled {
			out[st.name] = true
		}
		st.mu.Unlock()
	}
	return out
}

// relist starts the server, lists its tools, and writes the cache. The server stays
// connected only when it is always_on.
func (m *Manager) relist(ctx context.Context, st *serverState) error {
	st.dialMu.Lock()
	defer st.dialMu.Unlock()
	c, err := m.dialer()(ctx, st.name, st.config())
	if err != nil {
		m.logger().Warn("mcp: reload: cannot start the server", "server", st.name, "err", err.Error())
		st.noteErr(err, m.now())
		return err
	}
	defs, err := c.ListTools(ctx)
	if err != nil {
		st.noteErr(err, m.now())
		m.closeLater(c)
		return err
	}
	if err := m.writeCache(st.name, defs); err != nil {
		m.logger().Warn("mcp: cannot write the tool cache", "server", st.name, "err", err.Error())
	}
	st.mu.Lock()
	st.defs = defs
	keep := st.cfg.AlwaysOn
	if keep {
		st.conn, st.lastUsed = c, m.now()
	}
	st.mu.Unlock()
	if !keep {
		m.closeLater(c)
	}
	return nil
}

// Stats are the counts of the enabled servers and their tools.
type Stats struct {
	Servers, Tools int
	// Pending counts the tools in the tool lists that are not in the registry: a list that
	// changed after the last reload, or a name that a different tool has.
	Pending int
}

// Stats returns the counts of the enabled servers and their tools.
func (m *Manager) Stats() Stats {
	var s Stats
	for _, st := range m.states() {
		st.mu.Lock()
		if !st.disabled {
			s.Servers++
			s.Tools += len(st.defs)
			for _, d := range st.defs {
				if !st.registered[ToolName(st.name, d.Name)] && !st.filtered[d.Name] {
					s.Pending++
				}
			}
		}
		st.mu.Unlock()
	}
	return s
}

// Generation returns the MCP generation. Each Reload increments it. It is the
// Agent.MCPGen of the prompt key.
func (m *Manager) Generation() uint64 { return m.gen.Load() }

// Close stops all servers and waits until they have stopped.
func (m *Manager) Close() {
	m.stopAll()
	m.closing.Wait()
}

// stopAll closes all live connections in the background.
func (m *Manager) stopAll() {
	for _, st := range m.states() {
		st.mu.Lock()
		c := st.conn
		st.conn = nil
		st.mu.Unlock()
		if c != nil {
			m.closeLater(c)
		}
	}
}

// connected reports whether the server has a live connection.
func (m *Manager) connected(server string) bool {
	st := m.state(server)
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.conn != nil
}

func (m *Manager) state(name string) *serverState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.servers[name]
}

// states returns the server states in name order.
func (m *Manager) states() []*serverState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sortedStates()
}

// sortedStates returns the server states in name order. The caller holds m.mu.
func (m *Manager) sortedStates() []*serverState {
	out := make([]*serverState, 0, len(m.servers))
	for _, name := range slices.Sorted(maps.Keys(m.servers)) {
		out = append(out, m.servers[name])
	}
	return out
}

func (st *serverState) config() config.MCPServer {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.cfg
}

// dialTries returns the number of dial tries of the server entry, or maxDialTries when
// the entry gives 0.
func (st *serverState) dialTries() int {
	if n := st.config().MaxDialTries; n > 0 {
		return n
	}
	return maxDialTries
}

func (m *Manager) dialer() func(ctx context.Context, name string, s config.MCPServer) (conn, error) {
	if m.dial != nil {
		return m.dial
	}
	return func(ctx context.Context, name string, s config.MCPServer) (conn, error) {
		env := m.BaseEnv
		if env == nil {
			env = os.Environ()
		}
		c, err := dialWithLog(ctx, name, s, env, m.dotEnv(), m.logger())
		if err != nil {
			return nil, err
		}
		return c, nil
	}
}

// wait waits d, or until ctx ends.
func (m *Manager) wait(ctx context.Context, d time.Duration) error {
	if m.sleep != nil {
		return m.sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) logger() *slog.Logger {
	if m.Log != nil {
		return m.Log
	}
	return slog.Default()
}

// dotEnv returns the .env values for a dial: the store after a refresh, else DotEnv.
func (m *Manager) dotEnv() map[string]string {
	if m.EnvStore != nil {
		m.EnvStore.Refresh()
		return m.EnvStore.Snapshot()
	}
	return m.DotEnv
}

// ServerStatus is the state of one enabled MCP server, for the System page of the dashboard.
type ServerStatus struct {
	Name, Transport string
	Connected       bool
	// Tools is the count of the tools of the server that are in the registry. Classes counts
	// them by class.
	Tools int
	// ToolNames holds the raw MCP names of the tools in the registry, sorted. It is nil for a
	// server with no tool.
	ToolNames   []string
	Classes     map[string]int
	LastError   string
	LastErrorAt time.Time
	// HintTools holds the raw names of the tools in the registry that are read-class only from
	// the read-only hint of the server, sorted. It is nil for a server with no such tool.
	HintTools []string
}

// ServerStatus returns the state of each enabled server, in name order.
func (m *Manager) ServerStatus() []ServerStatus {
	var out []ServerStatus
	for _, st := range m.states() {
		st.mu.Lock()
		if st.disabled {
			st.mu.Unlock()
			continue
		}
		s := ServerStatus{Name: st.name, Connected: st.conn != nil, Classes: map[string]int{},
			LastError: st.lastErr, LastErrorAt: st.lastErrAt}
		switch {
		case len(st.cfg.Command) > 0:
			s.Transport = "stdio"
		case strings.ToLower(st.cfg.Transport) == "sse":
			s.Transport = "sse"
		default:
			s.Transport = "http"
		}
		for _, d := range st.defs {
			if !st.registered[ToolName(st.name, d.Name)] {
				continue
			}
			c, src, _ := ClassOf(st.name, d, st.cfg.Tools.Class)
			if src == SourceHint {
				s.HintTools = append(s.HintTools, d.Name)
			}
			s.Tools++
			s.ToolNames = append(s.ToolNames, d.Name)
			s.Classes[string(c)]++
		}
		slices.Sort(s.ToolNames)
		slices.Sort(s.HintTools)
		st.mu.Unlock()
		out = append(out, s)
	}
	return out
}
