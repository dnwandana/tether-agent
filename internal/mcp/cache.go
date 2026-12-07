package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/fsutil"
)

// cacheFile is the JSON shape of a tool cache file.
type cacheFile struct {
	Server string       `json:"server"`
	Tools  []cachedTool `json:"tools"`
}

type cachedTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
	ReadOnly    bool            `json:"read_only,omitempty"`
	Destructive *bool           `json:"destructive,omitempty"`
}

func (m *Manager) cachePath(server string) string {
	return filepath.Join(m.CacheDir, config.MCPSafeName(server)+".json")
}

// readCache returns the cached tool list of the server. A missing file returns an error
// that wraps os.ErrNotExist. A file of a different server also returns such an error, because
// two server names can have the same file name.
func (m *Manager) readCache(server string) ([]ToolDef, error) {
	b, err := os.ReadFile(m.cachePath(server))
	if err != nil {
		return nil, err
	}
	var f cacheFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", m.cachePath(server), err)
	}
	if f.Server != server {
		return nil, fmt.Errorf("%s holds the tools of the server %q: %w", m.cachePath(server), f.Server, os.ErrNotExist)
	}
	defs := make([]ToolDef, 0, len(f.Tools))
	for _, t := range f.Tools {
		defs = append(defs, ToolDef(t))
	}
	return defs, nil
}

// writeCache writes the tool list of the server atomically, with mode 0600.
func (m *Manager) writeCache(server string, defs []ToolDef) error {
	f := cacheFile{Server: server, Tools: make([]cachedTool, 0, len(defs))}
	for _, d := range defs {
		f.Tools = append(f.Tools, cachedTool(d))
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(m.cachePath(server), append(b, '\n'), fsutil.WriteOptions{MkdirMode: 0o700, TempPattern: ".mcp-*.tmp"})
}

// sameDefs reports whether two tool lists are equal.
func sameDefs(a, b []ToolDef) bool {
	return slices.EqualFunc(a, b, func(x, y ToolDef) bool {
		return x.Name == y.Name && x.Description == y.Description && string(x.InputSchema) == string(y.InputSchema) &&
			x.ReadOnly == y.ReadOnly && sameHint(x.Destructive, y.Destructive)
	})
}

// sameHint reports whether two optional hints are equal. It compares the values.
func sameHint(a, b *bool) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
