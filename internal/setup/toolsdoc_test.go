package setup

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/dnwandana/tether-agent/internal/app"
	"github.com/dnwandana/tether-agent/internal/security"
)

// The fallback of gen-tools-doc must give the same schema as the tool of the default config,
// so docs/TOOLS.md does not depend on python3 on the host.
func TestToolsDocFallbackMatchesDefaultSchema(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not on PATH, so app.New registers no execute_code")
	}
	t.Cleanup(func() { security.AddProtectedPathPatterns(nil) })
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(toolsDocConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := app.New(context.Background(), app.Options{DataDir: dir, LogStderr: true, LogWriter: io.Discard, Gateway: true})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	tl, ok := a.Registry.Get("execute_code")
	if !ok {
		t.Fatal("app.New registered no execute_code")
	}
	want, got := tl.Schema(), fallbackExecuteCode(a, dir).Schema()
	if got.Name != want.Name || got.Description != want.Description || string(got.Parameters) != string(want.Parameters) {
		t.Fatalf("the gen-tools-doc fallback differs from the default schema:\n got %q\nwant %q", got.Description, want.Description)
	}
}
