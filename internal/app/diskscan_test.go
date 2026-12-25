package app

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// fakeStat is a FileInfo with a changed Stat_t.
type fakeStat struct {
	fs.FileInfo
	st *syscall.Stat_t
}

func (f fakeStat) Sys() any { return f.st }

// statScanner returns a scanner that runs on each system. change edits the Stat_t of the entry
// with the base name. Its error is the error of the lstat call.
func statScanner(change func(name string, st *syscall.Stat_t) error) *folderScanner {
	return &folderScanner{goos: "linux", lstat: func(path string) (fs.FileInfo, error) {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		st := *info.Sys().(*syscall.Stat_t)
		if err := change(filepath.Base(path), &st); err != nil {
			return nil, err
		}
		return fakeStat{info, &st}, nil
	}}
}

// mib returns the number of 512-byte blocks of n MB.
func mib(n int64) int64 { return n * 2048 }

// putFiles writes one small file for each path below dir, with its folders.
func putFiles(t *testing.T, dir string, rels ...string) {
	t.Helper()
	for _, rel := range rels {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLargestFoldersOrderAndLimit(t *testing.T) {
	home := t.TempDir()
	putFiles(t, home, "a/f300", "b/x/f200", "b/x/f201", "c500", "d/f150", "e/f101", "exact100", "g/f120", ".tether/state.db")
	blocks := map[string]int64{"f300": mib(300), "f200": mib(200), "f201": mib(201), "c500": mib(500),
		"f150": mib(150), "f101": mib(101), "exact100": mib(100), "f120": mib(120)}
	s := statScanner(func(name string, st *syscall.Stat_t) error { st.Blocks = blocks[name]; return nil })
	list, complete := s.largest(ctx, home, filepath.Join(home, ".tether"), time.Minute)
	want := []diskEntry{{"~/c500", 500 << 20}, {"~/b", 401 << 20}, {"~/a", 300 << 20}, {"~/d", 150 << 20}, {"~/g", 120 << 20}}
	if !complete || !slices.Equal(list, want) {
		t.Fatalf("%v %v", list, complete)
	}
	// An entry of exactly 100 MB is not over 100 MB.
	blocks = map[string]int64{"exact100": mib(100), "f101": mib(100) + 1}
	if list, _ := s.largest(ctx, home, filepath.Join(home, ".tether"), time.Minute); !slices.Equal(list, []diskEntry{{"~/e", 100<<20 + 512}}) {
		t.Fatal(list)
	}
}

func TestLargestFoldersSkips(t *testing.T) {
	home, outside := t.TempDir(), t.TempDir()
	putFiles(t, home, "a/hard", "b/x", "mnt/big", "sub/inner/big", "sub/own", "bad/big", ".tether/state.db")
	putFiles(t, outside, "big")
	if err := os.Link(filepath.Join(home, "a", "hard"), filepath.Join(home, "b", "hard2")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	s := statScanner(func(name string, st *syscall.Stat_t) error {
		st.Blocks = 0
		switch name {
		case "hard", "hard2", "own":
			st.Blocks = mib(200)
		case "big":
			st.Blocks = mib(900)
		case "mnt", "inner": // A folder on another file system.
			st.Dev++
		case "bad":
			return fs.ErrPermission
		}
		return nil
	})
	list, complete := s.largest(ctx, home, filepath.Join(home, ".tether"), time.Minute)
	if want := []diskEntry{{"~/a", 200 << 20}, {"~/sub", 200 << 20}}; !complete || !slices.Equal(list, want) {
		t.Fatalf("%v %v", list, complete)
	}
}

func TestLargestFoldersCountsUsedBlocks(t *testing.T) {
	home := t.TempDir()
	putFiles(t, home, ".tether/state.db", "sparse")
	if err := os.Truncate(filepath.Join(home, "sparse"), 1<<30); err != nil {
		t.Fatal(err)
	}
	s := &folderScanner{goos: "linux"}
	if list, complete := s.largest(ctx, home, filepath.Join(home, ".tether"), time.Minute); len(list) != 0 || !complete {
		t.Fatalf("a sparse file uses few blocks: %v %v", list, complete)
	}
	s.minBytes = 1
	if list, _ := s.largest(ctx, home, filepath.Join(home, ".tether"), time.Minute); len(list) == 0 || list[0].Bytes >= 100<<20 {
		t.Fatal(list)
	}
}

func TestLargestFoldersDataFolder(t *testing.T) {
	home, data := t.TempDir(), filepath.Join(t.TempDir(), "data")
	putFiles(t, data, "big")
	s := statScanner(func(name string, st *syscall.Stat_t) error {
		st.Blocks = 0
		if name == "big" {
			st.Blocks = mib(200)
		}
		return nil
	})
	want := []diskEntry{{data, 200 << 20}}
	if list, _ := s.largest(ctx, home, data, time.Minute); !slices.Equal(list, want) {
		t.Fatal(list)
	}
	// A symlink in the home folder to the data folder does not hide it.
	link := filepath.Join(home, ".tether")
	if err := os.Symlink(data, link); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.largest(ctx, home, link, time.Minute); !slices.Equal(list, []diskEntry{{link, 200 << 20}}) {
		t.Fatal(list)
	}
}

func TestLargestFoldersNoScan(t *testing.T) {
	home := t.TempDir()
	calls := 0
	s := statScanner(func(string, *syscall.Stat_t) error { calls++; return nil })
	s.goos, s.minBytes = "darwin", 1
	if list, complete := s.largest(ctx, home, home, time.Minute); list != nil || !complete || calls != 0 {
		t.Fatalf("macOS: %v %v %d", list, complete, calls)
	}
	s.goos = "linux"
	if list, complete := s.largest(ctx, "", home, time.Minute); list != nil || !complete || calls != 0 {
		t.Fatalf("no home folder: %v %v %d", list, complete, calls)
	}
}

func TestLargestFoldersLeavesABlockedWalk(t *testing.T) {
	home := t.TempDir()
	putFiles(t, home, "a/f300", "b/f1", "b/stuck", "b/z", "c", ".tether/state.db")
	data := filepath.Join(home, ".tether")
	stuck, release := make(chan struct{}, 1), make(chan struct{})
	var late atomic.Int32
	s := statScanner(func(name string, st *syscall.Stat_t) error {
		st.Blocks = 0
		switch name {
		case "f300":
			st.Blocks = mib(300)
		case "f1":
			st.Blocks = mib(150)
		case "stuck":
			stuck <- struct{}{}
			<-release
		case "z", "c":
			late.Add(1)
		}
		return nil
	})
	want := []diskEntry{{"~/a", 300 << 20}, {"~/b", 150 << 20}}
	list, complete := s.largest(ctx, home, data, 500*time.Millisecond)
	if complete || !slices.Equal(list, want) {
		t.Fatalf("after the limit: %v %v", list, complete)
	}
	<-stuck
	if list, complete := s.largest(ctx, home, data, time.Minute); list != nil || !complete {
		t.Fatalf("while the old walk runs: %v %v", list, complete)
	}
	release <- struct{}{}
	for s.running.Load() {
		time.Sleep(time.Millisecond)
	}
	if late.Load() != 0 {
		t.Fatal("a walk that largest left must end before the next entry")
	}
	// The end of ctx also leaves the walk.
	cctx, cancel := context.WithCancel(ctx)
	go func() { <-stuck; cancel() }()
	list, complete = s.largest(cctx, home, data, time.Hour)
	if complete || !slices.Equal(list, want) {
		t.Fatalf("after the end of ctx: %v %v", list, complete)
	}
	close(release)
	for s.running.Load() {
		time.Sleep(time.Millisecond)
	}
	if late.Load() != 0 {
		t.Fatal("the second walk must end before the next entry")
	}
}
