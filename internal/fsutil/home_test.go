package fsutil

import (
	"path/filepath"
	"testing"
)

func TestExpandHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for in, want := range map[string]string{
		"~": home, "~/a/b": filepath.Join(home, "a", "b"), "~user/x": "~user/x",
		"/abs": "/abs", "a/~": "a/~", "": "",
	} {
		if got := ExpandHome(in); got != want {
			t.Errorf("ExpandHome(%q) = %q, want %q", in, got, want)
		}
	}
	t.Setenv("HOME", "")
	if got := ExpandHome("~/a"); got != "~/a" {
		t.Fatalf("with no home the path stays: %q", got)
	}
}
