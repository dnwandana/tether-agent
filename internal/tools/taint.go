package tools

import (
	"encoding/json"
	"maps"
	"net/url"
	"sort"
	"strings"

	"github.com/dnwandana/tether-agent/internal/security"
)

// maxOutsideHosts is the number of hosts that the set keeps.
const maxOutsideHosts = 20

// OutsideFacts are the facts of a run that read outside content: the sources, the hosts of
// the sources, and a count of each tool call. They hold no content.
type OutsideFacts struct {
	Sources, Hosts []string
	ToolCounts     map[string]int
}

// outsideSet is the Outside field of TurnState. TurnState.mu guards it. The maps are made on
// the first write.
type outsideSet struct {
	sources, hosts map[string]bool
	counts         map[string]int
}

// outsideInit makes the maps of the set when they do not exist. The caller holds t.mu.
func (t *TurnState) outsideInit() *outsideSet {
	s := &t.Outside
	if s.sources == nil {
		s.sources = map[string]bool{}
		s.hosts = map[string]bool{}
		s.counts = map[string]int{}
	}
	return s
}

func (s *outsideSet) addHost(host string) {
	h := validHost(host)
	if h == "" {
		return
	}
	if s.hosts[h] || len(s.hosts) < maxOutsideHosts {
		s.hosts[h] = true
	}
}

// validHost returns the lower-case host, or "" when it is not 1 to 253 characters of [a-z0-9.-].
func validHost(h string) string {
	h = strings.ToLower(h)
	if h == "" || len(h) > 253 {
		return ""
	}
	for _, r := range h {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '.' && r != '-' {
			return ""
		}
	}
	return h
}

// MarkOutside adds source, and host when it is valid, to the outside set of the run. An
// empty source does nothing. It also sets the outside flag of the script when env has one.
func MarkOutside(env *Env, source, host string) {
	if env == nil || source == "" {
		return
	}
	if env.ScriptOutside != nil {
		env.ScriptOutside.Store(true)
	}
	t := env.turn()
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.outsideInit()
	s.sources[source] = true
	s.addHost(host)
}

// Outside returns a copy of the outside facts of the run. A nil env gives the zero value.
func Outside(env *Env) OutsideFacts {
	if env == nil {
		return OutsideFacts{}
	}
	t := env.turn()
	t.mu.Lock()
	defer t.mu.Unlock()
	s := &t.Outside
	var f OutsideFacts
	for k := range s.sources {
		f.Sources = append(f.Sources, k)
	}
	for k := range s.hosts {
		f.Hosts = append(f.Hosts, k)
	}
	sort.Strings(f.Sources)
	sort.Strings(f.Hosts)
	if len(s.counts) > 0 {
		f.ToolCounts = make(map[string]int, len(s.counts))
		maps.Copy(f.ToolCounts, s.counts)
	}
	return f
}

// AddOutside adds each source, host, and count of f to the outside set of the run.
func AddOutside(env *Env, f OutsideFacts) {
	if env == nil || (len(f.Sources) == 0 && len(f.Hosts) == 0 && len(f.ToolCounts) == 0) {
		return
	}
	t := env.turn()
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.outsideInit()
	for _, k := range f.Sources {
		if k != "" {
			s.sources[k] = true
		}
	}
	for _, h := range f.Hosts {
		s.addHost(h)
	}
	for k, v := range f.ToolCounts {
		s.counts[k] += v
	}
}

// IsOutsideTool reports whether the tool returns text from outside the machine. The built-in
// tools take the answer from the Outside field of their row. Each MCP tool is outside.
func IsOutsideTool(name string) bool {
	return builtinSpecs[name].Outside || strings.HasPrefix(name, MCPPrefix)
}

// countTool adds one to the call count of the tool.
func countTool(env *Env, name string) {
	if env == nil {
		return
	}
	t := env.turn()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.outsideInit().counts[name]++
}

// noteOutside marks the run after a call of an outside tool. A terminal call marks the run
// only when it had no error and a part of the command is a network program. web_fetch marks the
// host of each URL of urls. browser_navigate marks the host of url.
func noteOutside(name string, t Tool, args json.RawMessage, env *Env, runErr error) {
	switch {
	case name == "terminal":
		if runErr != nil {
			return
		}
		var a struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(args, &a) != nil {
			return
		}
		for _, c := range security.ReadCommand(a.Command).Cmds {
			if prog, host, ok := security.IsNetworkProgram(c); ok {
				MarkOutside(env, "terminal:"+prog, host)
			}
		}
	case name == "browser_navigate":
		var a struct {
			URL string `json:"url"`
		}
		host := ""
		if json.Unmarshal(args, &a) == nil {
			if u, err := url.Parse(a.URL); err == nil {
				host = u.Hostname()
			}
		}
		MarkOutside(env, name, host)
	case name == "web_fetch":
		var a struct {
			URLs []string `json:"urls"`
		}
		if json.Unmarshal(args, &a) != nil || len(a.URLs) == 0 {
			MarkOutside(env, name, "")
			return
		}
		for _, raw := range a.URLs {
			host := ""
			if u, err := url.Parse(raw); err == nil {
				host = u.Hostname()
			}
			MarkOutside(env, name, host)
		}
	case strings.HasPrefix(name, MCPPrefix):
		MarkOutside(env, name, strings.TrimPrefix(t.Toolset(), MCPPrefix))
	case IsOutsideTool(name):
		MarkOutside(env, name, "")
	}
}
