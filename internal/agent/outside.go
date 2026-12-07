package agent

import (
	"maps"
	"slices"

	"github.com/dnwandana/tether-agent/internal/tools"
)

// queueOutside keeps f for the next turn of sessionKey. An empty key keeps nothing.
func (a *Agent) queueOutside(sessionKey string, f tools.OutsideFacts) {
	if sessionKey == "" {
		return
	}
	a.outsideMu.Lock()
	defer a.outsideMu.Unlock()
	if a.pendingOutside == nil {
		a.pendingOutside = map[string]tools.OutsideFacts{}
	}
	cur := a.pendingOutside[sessionKey]
	cur.Sources = unionStrings(cur.Sources, f.Sources)
	cur.Hosts = unionStrings(cur.Hosts, f.Hosts)
	if len(f.ToolCounts) > 0 {
		counts := make(map[string]int, len(cur.ToolCounts)+len(f.ToolCounts))
		maps.Copy(counts, cur.ToolCounts)
		for k, v := range f.ToolCounts {
			counts[k] += v
		}
		cur.ToolCounts = counts
	}
	a.pendingOutside[sessionKey] = cur
}

// takeOutside returns and deletes the kept facts of sessionKey.
func (a *Agent) takeOutside(sessionKey string) tools.OutsideFacts {
	a.outsideMu.Lock()
	defer a.outsideMu.Unlock()
	f := a.pendingOutside[sessionKey]
	delete(a.pendingOutside, sessionKey)
	return f
}

// unionStrings returns a and b with no repeats. It keeps the order of first use.
func unionStrings(a, b []string) []string {
	out := append([]string(nil), a...)
	for _, v := range b {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}
