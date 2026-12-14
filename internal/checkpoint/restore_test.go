package checkpoint

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/config"
)

// turnFixture makes the project app with a.txt, b.txt, and c.txt, and one turn of session s1
// that changes a.txt and b.txt. The owner then changes b.txt and adds d.txt. It returns the
// project and the hash of the checkpoint.
func turnFixture(t *testing.T, m *Manager, te *testEnv) (string, string) {
	t.Helper()
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"a.txt": "a1\n", "b.txt": "b1\n", "c.txt": "c1\n"})
	id := m.BeginTurn("s1", "fix the tests")
	if err := m.Take(ctx, id, app); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(app, "a.txt"), "a2\n")
	writeFile(t, filepath.Join(app, "b.txt"), "b2\n")
	m.EndTurn(ctx, id)
	writeFile(t, filepath.Join(app, "b.txt"), "b3 by the owner\n")
	writeFile(t, filepath.Join(app, "d.txt"), "new\n")
	all, _ := m.allMeta()
	return app, all[0].Hash
}

// readText returns the content of path, or "<none>" when it does not exist.
func readText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "<none>"
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRestoreSafeSet(t *testing.T) {
	m, te := newTestManager(t, nil)
	app, hash := turnFixture(t, m, te)
	res, err := m.Restore(context.Background(), hash[:7], false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Project != app || !reflect.DeepEqual(res.Restored, []string{"a.txt"}) || len(res.Refused) != 0 || res.Undo == "" {
		t.Fatalf("result = %+v", res)
	}
	for f, want := range map[string]string{"a.txt": "a1\n", "b.txt": "b3 by the owner\n", "c.txt": "c1\n", "d.txt": "new\n"} {
		if got := readText(t, filepath.Join(app, f)); got != want {
			t.Errorf("%s = %q, want %q", f, got, want)
		}
	}
}

func TestRestoreAll(t *testing.T) {
	m, te := newTestManager(t, nil)
	app, hash := turnFixture(t, m, te)
	res, err := m.Restore(context.Background(), hash, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Restored, []string{"a.txt", "b.txt", "d.txt"}) {
		t.Fatalf("restored %v", res.Restored)
	}
	for f, want := range map[string]string{"a.txt": "a1\n", "b.txt": "b1\n", "c.txt": "c1\n", "d.txt": "<none>"} {
		if got := readText(t, filepath.Join(app, f)); got != want {
			t.Errorf("%s = %q, want %q", f, got, want)
		}
	}
}

// TestRestoreUndo restores the "before rollback" point with all, which undoes the restore. The
// point is not in the list.
func TestRestoreUndo(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	app, hash := turnFixture(t, m, te)
	res, err := m.Restore(ctx, hash, true)
	if err != nil {
		t.Fatal(err)
	}
	x, err := m.readMeta(res.Undo)
	if err != nil || x.Kind != "before-rollback" || x.SessionID != "s1" || x.Project != app {
		t.Fatalf("undo point = %+v, %v", x, err)
	}
	if rows, _ := m.List([]string{"s1"}, 10); len(rows) != 1 || rows[0].Hash != hash {
		t.Fatalf("the list = %+v, want only the turn checkpoint", rows)
	}
	if _, err := m.Restore(ctx, res.Undo, true); err != nil {
		t.Fatal(err)
	}
	for f, want := range map[string]string{"a.txt": "a2\n", "b.txt": "b3 by the owner\n", "c.txt": "c1\n", "d.txt": "new\n"} {
		if got := readText(t, filepath.Join(app, f)); got != want {
			t.Errorf("%s = %q, want %q", f, got, want)
		}
	}
}

// TestRestorePathLeavesProject: the turn replaced the folder sub with a symlink to a folder
// outside the project. The restore must not write through the link.
func TestRestorePathLeavesProject(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"sub/x.txt": "x1\n"})
	outside := filepath.Join(te.Home, "outside")
	mkdirs(t, te.Home, "outside")
	id := m.BeginTurn("s1", "move sub")
	if err := m.Take(ctx, id, app); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(app, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(app, "sub")); err != nil {
		t.Fatal(err)
	}
	m.EndTurn(ctx, id)
	all, _ := m.allMeta()
	res, err := m.Restore(ctx, all[0].Hash, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Refused, []string{"sub/x.txt"}) {
		t.Fatalf("refused %v, want [sub/x.txt]", res.Refused)
	}
	if got := readText(t, filepath.Join(outside, "x.txt")); got != "<none>" {
		t.Fatalf("the restore wrote outside the project: %q", got)
	}
}

// TestRemoveGoneStaysInRoot: the remove of a gone file goes through the root of the project.
// A parent folder that is now a symlink to a folder outside the project stops the remove.
func TestRemoveGoneStaysInRoot(t *testing.T) {
	project, outside := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(project, "a.txt"), "a\n")
	writeFile(t, filepath.Join(outside, "x.txt"), "x\n")
	if err := os.Symlink(outside, filepath.Join(project, "sub")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := removeGone(root, "sub/x.txt"); err == nil {
		t.Fatal("the remove went through a symlink out of the project")
	}
	if got := readText(t, filepath.Join(outside, "x.txt")); got != "x\n" {
		t.Fatalf("a file outside the project changed: %q", got)
	}
	if err := removeGone(root, "a.txt"); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, filepath.Join(project, "a.txt")); got != "<none>" {
		t.Fatalf("a.txt = %q, want <none>", got)
	}
	if err := removeGone(root, "missing.txt"); err != nil {
		t.Fatalf("a file that is already gone is no error: %v", err)
	}
}

// TestRestoreNestedRepo: a file in a folder that became a nested repository is not restored,
// and the result names it.
func TestRestoreNestedRepo(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"lib/a.go": "v1\n", "main.go": "m1\n"})
	id := m.BeginTurn("s1", "vendor lib")
	if err := m.Take(ctx, id, app); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(app, "lib/.git/HEAD"), "ref: refs/heads/main\n")
	writeFile(t, filepath.Join(app, "lib/a.go"), "v2\n")
	writeFile(t, filepath.Join(app, "main.go"), "m2\n")
	m.EndTurn(ctx, id)
	all, _ := m.allMeta()
	res, err := m.Restore(ctx, all[0].Hash, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Refused, []string{"lib/a.go"}) || !reflect.DeepEqual(res.Restored, []string{"main.go"}) {
		t.Fatalf("result = %+v", res)
	}
	if got := readText(t, filepath.Join(app, "lib/a.go")); got != "v2\n" {
		t.Fatalf("lib/a.go = %q", got)
	}
}

// TestRestoreProjectGone: a project folder that was deleted or moved before the restore
// gives an error that names the folder, and no file outside the project changes.
func TestRestoreProjectGone(t *testing.T) {
	for _, how := range []string{"deleted", "moved"} {
		t.Run(how, func(t *testing.T) {
			m, te := newTestManager(t, nil)
			app, hash := turnFixture(t, m, te)
			sibling := filepath.Join(te.Home, "work", "notes.txt")
			writeFile(t, sibling, "keep\n")
			moved := filepath.Join(te.Home, "work", "app2")
			if how == "deleted" {
				if err := os.RemoveAll(app); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Rename(app, moved); err != nil {
				t.Fatal(err)
			}
			_, err := m.Restore(context.Background(), hash, true)
			if err == nil || !strings.Contains(err.Error(), app) {
				t.Fatalf("got %v, want an error that names %s", err, app)
			}
			if _, err := os.Stat(app); !os.IsNotExist(err) {
				t.Fatal("the restore made the project folder again")
			}
			if got := readText(t, sibling); got != "keep\n" {
				t.Fatalf("a file outside the project changed: %q", got)
			}
			if how == "moved" {
				if got := readText(t, filepath.Join(moved, "a.txt")); got != "a2\n" {
					t.Fatalf("the moved project changed: %q", got)
				}
			}
			if all, _ := m.allMeta(); len(all) != 1 {
				t.Fatalf("a failed restore must take no point, got %d checkpoints", len(all))
			}
		})
	}
}

func TestRestoreBusyAndBadHash(t *testing.T) {
	m, te := newTestManager(t, nil)
	_, hash := turnFixture(t, m, te)
	m.restoring.Store(true)
	if _, err := m.Restore(context.Background(), hash, false); !errors.Is(err, ErrRestoreBusy) {
		t.Fatalf("got %v, want ErrRestoreBusy", err)
	}
	m.restoring.Store(false)
	if _, err := m.Restore(context.Background(), "nothex!", false); !errors.Is(err, ErrNoCheckpoint) {
		t.Fatalf("got %v, want ErrNoCheckpoint", err)
	}
	if ErrRestoreBusy.Error() != "checkpoints: a restore runs" {
		t.Fatal(ErrRestoreBusy)
	}
}

// bigText is one byte over the file size limit of 1 MB.
var bigText = strings.Repeat("b", 1<<20+1)

// oneMB sets max_file_size_mb to 1.
func oneMB(c *config.CheckpointsConfig) { c.MaxFileSizeMB = 1 }

// TestRestoreKeepsFileOverLimitAtCheckpoint: big.bin was over the size limit at the
// checkpoint, so the checkpoint has no copy. The turn made it smaller. The restore must not
// delete it.
func TestRestoreKeepsFileOverLimitAtCheckpoint(t *testing.T) {
	m, te := newTestManager(t, oneMB)
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"big.bin": bigText, "a.txt": "a1\n"})
	id := m.BeginTurn("s1", "shrink")
	if err := m.Take(ctx, id, app); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(app, "big.bin"), "small\n")
	writeFile(t, filepath.Join(app, "a.txt"), "a2\n")
	m.EndTurn(ctx, id)
	all, _ := m.allMeta()
	if len(all) != 1 || !reflect.DeepEqual(all[0].Skipped, []string{"big.bin"}) {
		t.Fatalf("meta = %+v", all)
	}
	res, err := m.Restore(ctx, all[0].Hash, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Refused, []string{"big.bin"}) || !reflect.DeepEqual(res.Restored, []string{"a.txt"}) {
		t.Fatalf("result = %+v", res)
	}
	if got := readText(t, filepath.Join(app, "big.bin")); got != "small\n" {
		t.Fatalf("big.bin = %q", got)
	}
}

// TestRestoreKeepsSkippedFolder: at the checkpoint, lib was a nested repository and cache had
// a CACHEDIR.TAG marker, so the checkpoint has no copy of them. The turn removed the markers.
// The restore must not delete their files.
func TestRestoreKeepsSkippedFolder(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{
		"lib/.git/HEAD": "ref: refs/heads/main\n", "lib/a.go": "v1\n",
		"cache/CACHEDIR.TAG": "Signature: 8a477f597d28d172789f06886806bc55\n", "cache/x.dat": "c1\n",
		"main.go": "m1\n",
	})
	id := m.BeginTurn("s1", "unvendor lib")
	if err := m.Take(ctx, id, app); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(app, "lib/.git")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(app, "cache/CACHEDIR.TAG")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(app, "lib/a.go"), "v2\n")
	writeFile(t, filepath.Join(app, "main.go"), "m2\n")
	m.EndTurn(ctx, id)
	all, _ := m.allMeta()
	if len(all) != 1 || !reflect.DeepEqual(all[0].Skipped, []string{"cache/", "lib/"}) {
		t.Fatalf("meta = %+v", all)
	}
	res, err := m.Restore(ctx, all[0].Hash, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Refused, []string{"cache/x.dat", "lib/a.go"}) || !reflect.DeepEqual(res.Restored, []string{"main.go"}) {
		t.Fatalf("result = %+v", res)
	}
	for f, want := range map[string]string{"lib/a.go": "v2\n", "cache/x.dat": "c1\n", "main.go": "m1\n"} {
		if got := readText(t, filepath.Join(app, f)); got != want {
			t.Errorf("%s = %q, want %q", f, got, want)
		}
	}
}

// TestRestoreRefusesFileThePointCannotStore: the turn made f.bin larger than the size limit.
// The "before rollback" point cannot store it, so Undo could not bring it back. The restore
// must not overwrite it.
func TestRestoreRefusesFileThePointCannotStore(t *testing.T) {
	m, te := newTestManager(t, oneMB)
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"f.bin": "small\n", "a.txt": "a1\n"})
	id := m.BeginTurn("s1", "grow")
	if err := m.Take(ctx, id, app); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(app, "f.bin"), bigText)
	writeFile(t, filepath.Join(app, "a.txt"), "a2\n")
	m.EndTurn(ctx, id)
	all, _ := m.allMeta()
	res, err := m.Restore(ctx, all[0].Hash, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Refused, []string{"f.bin"}) || !reflect.DeepEqual(res.Restored, []string{"a.txt"}) {
		t.Fatalf("result = %+v", res)
	}
	if got := readText(t, filepath.Join(app, "f.bin")); got != bigText {
		t.Fatalf("f.bin has %d bytes, want the large file", len(got))
	}
}

// TestRestoreUndoKeepsFileOverLimit: big.bin was over the size limit at the restore, so the
// "before rollback" point has no copy. The owner made it smaller later. The undo of the
// restore must not delete it.
func TestRestoreUndoKeepsFileOverLimit(t *testing.T) {
	m, te := newTestManager(t, oneMB)
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"a.txt": "a1\n", "big.bin": bigText})
	id := m.BeginTurn("s1", "edit")
	if err := m.Take(ctx, id, app); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(app, "a.txt"), "a2\n")
	m.EndTurn(ctx, id)
	all, _ := m.allMeta()
	res, err := m.Restore(ctx, all[0].Hash, true)
	if err != nil || !reflect.DeepEqual(res.Restored, []string{"a.txt"}) || res.Undo == "" {
		t.Fatalf("restore = %+v, %v", res, err)
	}
	if x, err := m.readMeta(res.Undo); err != nil || !reflect.DeepEqual(x.Skipped, []string{"big.bin"}) {
		t.Fatalf("point = %+v, %v", x, err)
	}
	writeFile(t, filepath.Join(app, "big.bin"), "small\n")
	undo, err := m.Restore(ctx, res.Undo, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(undo.Refused, []string{"big.bin"}) || !reflect.DeepEqual(undo.Restored, []string{"a.txt"}) {
		t.Fatalf("undo = %+v", undo)
	}
	for f, want := range map[string]string{"a.txt": "a2\n", "big.bin": "small\n"} {
		if got := readText(t, filepath.Join(app, f)); got != want {
			t.Errorf("%s = %q, want %q", f, got, want)
		}
	}
}

// TestRestoreSkipListCapped: when the skip list of the checkpoint reached its limit, the
// restore deletes no file that the checkpoint does not hold.
func TestRestoreSkipListCapped(t *testing.T) {
	m, te := newTestManager(t, oneMB)
	old := maxSkipped
	maxSkipped = 1
	t.Cleanup(func() { maxSkipped = old })
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"a.txt": "a1\n", "big1.bin": bigText, "big2.bin": bigText})
	id := m.BeginTurn("s1", "add a file")
	if err := m.Take(ctx, id, app); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(app, "a.txt"), "a2\n")
	writeFile(t, filepath.Join(app, "new.txt"), "n\n")
	m.EndTurn(ctx, id)
	all, _ := m.allMeta()
	if !all[0].SkippedCapped {
		t.Fatalf("meta = %+v, want a capped skip list", all[0])
	}
	res, err := m.Restore(ctx, all[0].Hash, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Refused, []string{"new.txt"}) || !reflect.DeepEqual(res.Restored, []string{"a.txt"}) {
		t.Fatalf("result = %+v", res)
	}
	if got := readText(t, filepath.Join(app, "new.txt")); got != "n\n" {
		t.Fatalf("new.txt = %q", got)
	}
}

// TestRestoreNothingLeftTakesNoPoint: when the restore refuses each file, it takes no "before
// rollback" point and gives no Undo.
func TestRestoreNothingLeftTakesNoPoint(t *testing.T) {
	m, te := newTestManager(t, oneMB)
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"f.bin": "small\n"})
	id := m.BeginTurn("s1", "grow")
	if err := m.Take(ctx, id, app); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(app, "f.bin"), bigText)
	m.EndTurn(ctx, id)
	all, _ := m.allMeta()
	res, err := m.Restore(ctx, all[0].Hash, true)
	if err != nil || !reflect.DeepEqual(res.Refused, []string{"f.bin"}) || len(res.Restored) != 0 || res.Undo != "" {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if n := len(hashes(t, m)); n != 1 {
		t.Fatalf("got %d checkpoints, want no new point", n)
	}
}

// TestPreviewProjectGoneKeepsCheckpoint: when the project folder is gone, Preview returns the
// error and the checkpoint, so the caller can check its session.
func TestPreviewProjectGoneKeepsCheckpoint(t *testing.T) {
	m, te := newTestManager(t, nil)
	app, hash := turnFixture(t, m, te)
	if err := os.RemoveAll(app); err != nil {
		t.Fatal(err)
	}
	p, err := m.Preview(context.Background(), hash[:7])
	if err == nil || !strings.Contains(err.Error(), "does not exist. It was deleted or moved") {
		t.Fatalf("got %v", err)
	}
	if p.Hash != hash || p.SessionID != "s1" || p.Kind != "turn" || p.Project != app || p.Restore != nil {
		t.Fatalf("preview = %+v", p)
	}
}
