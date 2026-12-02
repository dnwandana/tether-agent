package checkpoint

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
)

// hashes returns the Hash of each checkpoint, oldest first.
func hashes(t *testing.T, m *Manager) []string {
	t.Helper()
	all, err := m.allMeta()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, x := range all {
		out = append(out, x.Hash)
	}
	return out
}

func TestPruneByCount(t *testing.T) {
	m, te := newTestManager(t, nil)
	app := newProject(t, te, "app", map[string]string{"a.txt": "0"})
	var cps []Meta
	for i := range 3 {
		writeFile(t, filepath.Join(app, "a.txt"), strings.Repeat("x", i+1))
		te.Now = te.Now.Add(time.Minute)
		cps = append(cps, makeCheckpoint(t, m, app, "s1"))
	}
	m.o.Cfg.MaxSnapshots = 1
	if err := m.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := hashes(t, m); len(got) != 1 || got[0] != cps[2].Hash {
		t.Fatalf("got %v, want only the newest", got)
	}
	if keeps := gitOut(t, m, "for-each-ref", "--format=%(refname)", "refs/tether-keep/"); keeps != keepRef(cps[2].Hash) {
		t.Fatalf("keep refs = %q", keeps)
	}
}

// TestPruneByProjectAge counts from the last checkpoint of a project, not from the age of
// each checkpoint, and runs at most once a day.
func TestPruneByProjectAge(t *testing.T) {
	m, te := newTestManager(t, nil) // retention_days 7
	ctx := context.Background()
	t0 := te.Now
	a := newProject(t, te, "a", map[string]string{"x.txt": "1"})
	b := newProject(t, te, "b", map[string]string{"x.txt": "1"})
	makeCheckpoint(t, m, a, "s1")
	makeCheckpoint(t, m, b, "s1") // b at t0
	te.Now = t0.Add(6 * 24 * time.Hour)
	writeFile(t, filepath.Join(b, "x.txt"), "2")
	bNew := makeCheckpoint(t, m, b, "s1") // b at t0 + 6 days
	te.Now = t0.Add(12*24*time.Hour + 12*time.Hour)
	if err := m.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	all, _ := m.allMeta()
	if len(all) != 2 || all[0].Project != b || all[1].Hash != bNew.Hash {
		t.Fatalf("after the first prune: %+v; want the 2 checkpoints of b", all)
	}
	if h, _ := m.head(ctx, a); h != "" {
		t.Fatalf("project a keeps its ref: %s", h)
	}
	te.Now = t0.Add(13*24*time.Hour + 6*time.Hour) // b is 7.25 days old, but 18 h after the last prune
	if err := m.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(hashes(t, m)); n != 2 {
		t.Fatalf("the age prune ran twice in one day: %d left", n)
	}
	te.Now = t0.Add(13*24*time.Hour + 13*time.Hour) // 25 h after the first prune
	if err := m.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(hashes(t, m)); n != 0 {
		t.Fatalf("got %d checkpoints, want 0", n)
	}
}

// TestPruneBySize removes the oldest checkpoints until the store is under the limit. The test
// sets the gc expiry to now, because the objects of the test are new.
func TestPruneBySize(t *testing.T) {
	m, te := newTestManager(t, func(c *config.CheckpointsConfig) { c.MaxTotalSizeMB = 1 })
	old := gcExpire
	gcExpire = "now"
	t.Cleanup(func() { gcExpire = old })
	app := newProject(t, te, "app", nil)
	random := func() string {
		b := make([]byte, 700<<10)
		rand.Read(b)
		return string(b)
	}
	writeFile(t, filepath.Join(app, "blob.bin"), random())
	first := makeCheckpoint(t, m, app, "s1")
	te.Now = te.Now.Add(time.Minute)
	writeFile(t, filepath.Join(app, "blob.bin"), random())
	second := makeCheckpoint(t, m, app, "s1")
	if size, _ := StoreSize(te.Data); size <= 1<<20 {
		t.Fatalf("the fixture is too small: %d bytes", size)
	}
	te.Now = te.Now.Add(2 * time.Hour) // both are older than the gc expiry of the take
	if err := m.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := hashes(t, m)
	if len(got) != 1 || got[0] != second.Hash || got[0] == first.Hash {
		t.Fatalf("got %v, want only the newer checkpoint", got)
	}
	if size, _ := StoreSize(te.Data); size > 1<<20 {
		t.Fatalf("the store is still %d bytes", size)
	}
}

func TestPruneOff(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	m := New(Options{Cfg: config.CheckpointsConfig{Enabled: false, MaxSnapshots: 20}, DataDir: data})
	if err := m.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(data); !os.IsNotExist(err) {
		t.Fatal("an off manager must not touch the disk")
	}
}

func TestStoreSize(t *testing.T) {
	data := t.TempDir()
	if n, err := StoreSize(data); n != 0 || err != nil {
		t.Fatalf("a missing folder: %d, %v", n, err)
	}
	writeFile(t, filepath.Join(data, "checkpoints/store/objects/ab/cdef"), strings.Repeat("x", 1000))
	writeFile(t, filepath.Join(data, "checkpoints/meta/a.json"), strings.Repeat("y", 24))
	writeFile(t, filepath.Join(data, "state.db"), strings.Repeat("z", 5000))
	if n, err := StoreSize(data); n != 1024 || err != nil {
		t.Fatalf("got %d, %v; want 1024", n, err)
	}
}

// TestPruneBySizeStopsWhenNothingIsFreed keeps the gc expiry of one hour. The objects of the
// test are new, so gc keeps them and no removal frees space. The size prune must stop after
// one removal, and must not remove each old checkpoint.
func TestPruneBySizeStopsWhenNothingIsFreed(t *testing.T) {
	m, te := newTestManager(t, func(c *config.CheckpointsConfig) { c.MaxTotalSizeMB = 1 })
	app := newProject(t, te, "app", nil)
	for range 4 {
		b := make([]byte, 400<<10)
		rand.Read(b)
		writeFile(t, filepath.Join(app, "blob.bin"), string(b))
		te.Now = te.Now.Add(time.Minute)
		makeCheckpoint(t, m, app, "s1")
	}
	if size, _ := StoreSize(te.Data); size <= 1<<20 {
		t.Fatalf("the fixture is too small: %d bytes", size)
	}
	te.Now = te.Now.Add(2 * time.Hour) // each checkpoint is older than sizeMinAge
	if err := m.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(hashes(t, m)); n != 3 {
		t.Fatalf("got %d checkpoints, want 3: the prune must stop after a removal that freed no space", n)
	}
	if !strings.Contains(te.Log.String(), "freed no space") {
		t.Fatalf("log = %s", te.Log.String())
	}
}
