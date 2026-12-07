package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigDocDelete(t *testing.T) {
	c := mustConfigDoc(t, "# top\nproviders:\n  primary:\n    format: openai # the old format\n    base_url: https://x/v1\n    model: m # my model\n")
	c.delete("providers", "primary", "format")
	c.delete("providers", "primary", "base_url")
	// An absent key or path is no error.
	c.delete("providers", "primary", "format")
	c.delete("providers", "nothing", "format")
	c.delete("agent")
	b, err := c.bytes()
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	if strings.Contains(got, "format") || strings.Contains(got, "base_url") ||
		!strings.Contains(got, "# top") || !strings.Contains(got, "model: m # my model") {
		t.Fatal(got)
	}
}

func TestAtomicWriteKeepsRules(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.yaml")
	if err := atomicWrite(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	left, _ := filepath.Glob(filepath.Join(dir, ".config.yaml.tmp*"))
	if st.Mode().Perm() != 0o644 || len(left) != 0 {
		t.Fatal(st.Mode(), left)
	}
	missing := filepath.Join(dir, "missing", "config.yaml")
	if err := atomicWrite(missing, nil, 0o600); err == nil || !strings.HasPrefix(err.Error(), "setup: cannot write "+missing+": ") {
		t.Fatal(err)
	}
}
