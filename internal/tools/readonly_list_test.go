package tools_test

import (
	"context"
	"testing"

	"github.com/dnwandana/tether-agent/internal/security"
	"github.com/dnwandana/tether-agent/internal/setup"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// TestEachToolHasSpec: a new built-in tool fails this test until it has a row in builtinSpecs
// with a read-only rule. A tool implements ReadOnlyCaller exactly when its rule is per call.
func TestEachToolHasSpec(t *testing.T) {
	t.Cleanup(security.ResetPolicy)
	r, done, err := setup.ToolsDocRegistry(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	specs := tools.Specs()
	registered := map[string]bool{}
	for _, tl := range r.All() {
		name := tl.Name()
		registered[name] = true
		sp, ok := specs[name]
		if !ok || sp.ReadOnly == tools.ReadOnlyUnset {
			t.Errorf("%s has no read-only rule; add a row to builtinSpecs in internal/tools/spec.go", name)
			continue
		}
		_, has := tl.(tools.ReadOnlyCaller)
		if want := sp.ReadOnly == tools.ReadOnlyPerCall; has != want {
			t.Errorf("%s: ReadOnlyCaller is %v, want %v", name, has, want)
		}
	}
	for name := range specs {
		if !registered[name] {
			t.Errorf("builtinSpecs has a row for %s, which is not a registered tool", name)
		}
	}
}
