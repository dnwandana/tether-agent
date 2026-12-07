package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

// pathsCheckpointer records the paths that Before gets.
type pathsCheckpointer struct {
	mu    sync.Mutex
	calls [][]string
}

func (f *pathsCheckpointer) Before(_ context.Context, _ *Env, _ string, _ json.RawMessage, paths []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, paths)
}

// TestCheckpointGetsResolvedPaths checks that Dispatch resolves the path of write_file and
// patch one time and passes it to the checkpointer. A terminal call gets no paths.
func TestCheckpointGetsResolvedPaths(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, args, workDir string
		want                []string
	}{
		{"write_file", `{"path":"sub/f.txt"}`, "/w", []string{"/w/sub/f.txt"}},
		{"patch", `{"path":"sub/f.txt"}`, "", []string{filepath.Join(cwd, "sub/f.txt")}},
		{"terminal", `{"command":"rm a"}`, "/w", nil},
	} {
		cp := &pathsCheckpointer{}
		r := NewRegistry()
		r.SetCheckpointer(cp)
		r.Register(fakeTool{name: c.name, set: "file", out: "ok"})
		env := &Env{CheckpointTurn: "t1", WorkDir: c.workDir}
		r.Dispatch(context.Background(), c.name, json.RawMessage(c.args), env, map[string]bool{c.name: true})
		if len(cp.calls) != 1 || !reflect.DeepEqual(cp.calls[0], c.want) {
			t.Errorf("%s %s workDir %q: paths = %v, want %v", c.name, c.args, c.workDir, cp.calls, c.want)
		}
	}
}
