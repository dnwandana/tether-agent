package setup

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// probationJSON is the probation file that tether update writes.
const probationJSON = `{"from":"0.26.1","to":"0.27.0","at":5}`

// guardDirs is a bin folder and a data folder with a space in each path, as a unit can have.
type guardDirs struct{ bin, data string }

func newGuardDirs(t *testing.T) guardDirs {
	t.Helper()
	base := t.TempDir()
	g := guardDirs{bin: filepath.Join(base, "bin dir", "tether"), data: filepath.Join(base, "data dir")}
	for _, d := range []string{filepath.Dir(g.bin), filepath.Join(g.data, "update")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

func (g guardDirs) upd(name string) string { return filepath.Join(g.data, "update", name) }

// put writes one file. An empty text removes it.
func put(t *testing.T, path, text string) {
	t.Helper()
	if text == "" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return
	}
	if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
}

// text returns the trimmed text of a file, or "-" when the file does not exist.
func text(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "-"
	}
	return strings.TrimSpace(string(b))
}

// runScript runs one guard script with sh, as an ExecStartPre line does.
func (g guardDirs) runScript(t *testing.T, script string) {
	t.Helper()
	out, err := exec.Command("sh", "-c", script, "tether-guard", g.bin, g.data).CombinedOutput()
	if err != nil {
		t.Fatalf("the guard script must exit 0: %v: %s", err, out)
	}
}

// run runs the guard lines of one start in the order of the unit.
func (g guardDirs) run(t *testing.T) {
	t.Helper()
	for _, script := range guardScripts {
		g.runScript(t, script)
	}
}

// state returns bin, bin.prev, bin.failed, probation.json, probation.count,
// probation.swap, and rolled-back.json.
func (g guardDirs) state() []string {
	return []string{text(g.bin), text(g.bin + ".prev"), text(g.bin + ".failed"), text(g.upd("probation.json")),
		text(g.upd("probation.count")), text(g.upd("probation.swap")), text(g.upd("rolled-back.json"))}
}

func wantState(t *testing.T, step string, g guardDirs, want ...string) {
	t.Helper()
	if got := g.state(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("%s: state %q, want %q", step, got, want)
	}
}

// dirFiles returns the name and the text of each file in dir.
func dirFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name()+"="+text(filepath.Join(dir, e.Name())))
	}
	return out
}

func TestGuardScript(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	rolledBack := []string{"old", "-", "new", "-", "-", "-", probationJSON}

	t.Run("counts 1 to 3 change nothing and count 4 swaps", func(t *testing.T) {
		g := newGuardDirs(t)
		put(t, g.bin, "new")
		put(t, g.bin+".prev", "old")
		put(t, g.upd("probation.json"), probationJSON)
		for _, n := range []string{"1", "2", "3"} {
			g.run(t)
			wantState(t, "start "+n, g, "new", "old", "-", probationJSON, n, "-", "-")
		}
		g.run(t)
		wantState(t, "start 4", g, rolledBack...)
		g.run(t)
		wantState(t, "start 5", g, rolledBack...)
	})
	t.Run("a stop after the count line made the marker", func(t *testing.T) {
		g := newGuardDirs(t)
		put(t, g.bin, "new")
		put(t, g.bin+".prev", "old")
		put(t, g.upd("probation.swap"), probationJSON)
		put(t, g.upd("probation.count"), "4")
		g.run(t)
		wantState(t, "repair", g, rolledBack...)
	})
	t.Run("a stop after the first rename", func(t *testing.T) {
		g := newGuardDirs(t)
		put(t, g.bin+".failed", "new")
		put(t, g.bin+".prev", "old")
		put(t, g.upd("probation.swap"), probationJSON)
		put(t, g.upd("probation.count"), "4")
		g.run(t)
		wantState(t, "repair", g, rolledBack...)
	})
	t.Run("a stop after the swap line", func(t *testing.T) {
		g := newGuardDirs(t)
		put(t, g.bin, "old")
		put(t, g.bin+".failed", "new")
		put(t, g.upd("probation.swap"), probationJSON)
		put(t, g.upd("probation.count"), "4")
		g.run(t)
		wantState(t, "repair", g, rolledBack...)
	})
	t.Run("no prev", func(t *testing.T) {
		g := newGuardDirs(t)
		put(t, g.bin, "new")
		put(t, g.upd("probation.json"), probationJSON)
		for range 5 {
			g.run(t)
		}
		wantState(t, "5 starts", g, "new", "-", "-", probationJSON, "5", "-", "-")
	})
	t.Run("no probation file", func(t *testing.T) {
		g := newGuardDirs(t)
		put(t, g.bin, "new")
		put(t, g.bin+".prev", "old")
		g.run(t)
		wantState(t, "start", g, "new", "old", "-", "-", "-", "-", "-")
	})
	t.Run("a bad count starts again at 1", func(t *testing.T) {
		g := newGuardDirs(t)
		put(t, g.bin, "new")
		put(t, g.bin+".prev", "old")
		put(t, g.upd("probation.json"), probationJSON)
		put(t, g.upd("probation.count"), "x")
		g.run(t)
		wantState(t, "start", g, "new", "old", "-", probationJSON, "1", "-", "-")
	})
	t.Run("no data folder", func(t *testing.T) {
		g := newGuardDirs(t)
		put(t, g.bin, "new")
		g.data = filepath.Join(g.data, "missing")
		g.run(t)
		wantState(t, "start", g, "new", "-", "-", "-", "-", "-", "-")
	})
	// A bin folder that the user cannot write makes the swap fail. The marker goes back to
	// probation.json, so a later start does not swap a good release with an old marker.
	t.Run("a failed swap leaves no marker", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can write a read-only folder")
		}
		g := newGuardDirs(t)
		put(t, g.bin, "new")
		put(t, g.bin+".prev", "old")
		put(t, g.upd("probation.json"), probationJSON)
		put(t, g.upd("probation.count"), "3")
		binDir := filepath.Dir(g.bin)
		if err := os.Chmod(binDir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(binDir, 0o755) })
		g.run(t)
		wantState(t, "start 4", g, "new", "old", "-", probationJSON, "4", "-", "-")
		g.run(t)
		wantState(t, "start 5", g, "new", "old", "-", probationJSON, "5", "-", "-")
		// The gateway of the new release ends the probation: no marker is left to act on.
		put(t, g.upd("probation.json"), "")
		put(t, g.upd("probation.count"), "")
		g.run(t)
		wantState(t, "after the end", g, "new", "old", "-", "-", "-", "-", "-")
		// When the folder becomes writable, the next start of an open probation swaps.
		if err := os.Chmod(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		put(t, g.upd("probation.json"), probationJSON)
		put(t, g.upd("probation.count"), "3")
		g.run(t)
		wantState(t, "writable", g, rolledBack...)
	})
	// mv as root follows a symlink to a folder, so the swap line refuses each link.
	t.Run("a symlink at bin.failed stops the swap", func(t *testing.T) {
		g := newGuardDirs(t)
		outside := t.TempDir()
		put(t, g.bin, "new")
		put(t, g.bin+".prev", "old")
		if err := os.Symlink(outside, g.bin+".failed"); err != nil {
			t.Fatal(err)
		}
		put(t, g.upd("probation.json"), probationJSON)
		put(t, g.upd("probation.count"), "3")
		g.run(t)
		wantState(t, "start 4", g, "new", "old", "-", probationJSON, "4", "-", "-")
		if files := dirFiles(t, outside); len(files) != 0 {
			t.Fatalf("the swap wrote in the link target: %q", files)
		}
	})
}

// TestGuardSwapWritesNoDataFile checks the root boundary: the swap line can run as root, so
// it must not write in the data folder, which the service user owns.
func TestGuardSwapWritesNoDataFile(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	if strings.Count(guardSwap, "$2") != 1 || !strings.Contains(guardSwap, `[ ! -f "$2/update/probation.swap" ]`) {
		t.Fatalf("the swap line may only test for the marker in the data folder: %s", guardSwap)
	}
	g := newGuardDirs(t)
	put(t, g.bin, "new")
	put(t, g.bin+".prev", "old")
	put(t, g.upd("probation.swap"), probationJSON)
	put(t, g.upd("probation.count"), "4")
	before := dirFiles(t, filepath.Join(g.data, "update"))
	g.runScript(t, guardSwap)
	if after := dirFiles(t, filepath.Join(g.data, "update")); !slices.Equal(before, after) {
		t.Fatalf("the swap line changed the data folder: %q, want %q", after, before)
	}
	wantState(t, "swap", g, "old", "-", "new", "-", "4", probationJSON, "-")
}
