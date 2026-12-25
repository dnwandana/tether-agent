package app

import (
	"cmp"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// diskEntryMin is the size that an entry of the list must be over: 100 MB.
const diskEntryMin = 100 << 20

// diskEntryMax is the most entries of the list.
const diskEntryMax = 5

// diskEntry is one child of the home folder, or the data folder, with its used bytes.
type diskEntry struct {
	Name  string
	Bytes uint64
}

// folderScanner measures the largest entries of the home folder. The zero value is ready.
// Tests set the fields minBytes, lstat, and goos.
type folderScanner struct {
	// running is true while a walk runs, also after largest left the walk.
	running atomic.Bool
	// minBytes replaces diskEntryMin. 0 uses diskEntryMin.
	minBytes uint64
	// lstat reads one entry. Nil uses os.Lstat.
	lstat func(path string) (fs.FileInfo, error)
	// goos is the operating system. An empty value uses runtime.GOOS.
	goos string
}

// folderWalk is one walk. Only the goroutine of the walk uses dev and seen.
type folderWalk struct {
	lstat func(path string) (fs.FileInfo, error)
	// stop ends the walk before its next entry.
	stop atomic.Bool
	// dev is the device of the data folder.
	dev uint64
	// seen holds the device and the inode of each counted file with two or more hard links.
	seen map[[2]uint64]bool

	// mu guards entries. The last entry is the one that the walk reads now.
	mu      sync.Mutex
	entries []diskEntry
}

// largest returns the largest children of home, and the data folder when it is not in home.
// The list is in descending order. complete is false when the walk did not end before limit
// or before the end of ctx. The list then holds the sizes that the walk counted.
//
// A file system call on a dead mount can block for ever, and a context cannot stop it. So the
// walk runs in its own goroutine, and largest can leave it. While such a walk runs, largest
// starts no new walk. macOS gets no scan, because a read of some folders there can open a
// permission dialog.
func (s *folderScanner) largest(ctx context.Context, home, dataDir string, limit time.Duration) (list []diskEntry, complete bool) {
	if cmp.Or(s.goos, runtime.GOOS) == "darwin" || home == "" || !s.running.CompareAndSwap(false, true) {
		return nil, true
	}
	w := &folderWalk{lstat: s.lstat, seen: map[[2]uint64]bool{}}
	if w.lstat == nil {
		w.lstat = os.Lstat
	}
	done := make(chan struct{})
	go func() {
		w.run(home, dataDir)
		// Clear running first, so a call after a complete walk can start a new walk.
		s.running.Store(false)
		close(done)
	}()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-done:
		complete = true
	case <-ctx.Done():
	case <-timer.C:
	}
	w.stop.Store(true)
	w.mu.Lock()
	list = slices.Clone(w.entries)
	w.mu.Unlock()

	minBytes := cmp.Or(s.minBytes, diskEntryMin)
	list = slices.DeleteFunc(list, func(e diskEntry) bool { return e.Bytes <= minBytes })
	// The stable sort keeps the walk order of entries with the same size.
	slices.SortStableFunc(list, func(a, b diskEntry) int { return cmp.Compare(b.Bytes, a.Bytes) })
	return list[:min(len(list), diskEntryMax)], complete
}

// run does the walk. All its file system calls can block.
func (w *folderWalk) run(home, dataDir string) {
	data := resolvePath(dataDir)
	st, ok := w.stat(data)
	if !ok {
		return
	}
	w.dev = uint64(st.Dev)
	// os.ReadDir can give some entries together with an error.
	children, _ := os.ReadDir(home)
	for _, c := range children {
		w.entry("~/"+c.Name(), filepath.Join(home, c.Name()))
	}
	rel, err := filepath.Rel(resolvePath(home), data)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		w.entry(dataDir, data)
	}
}

// resolvePath returns the absolute path without symlinks. A step that fails keeps the path.
func resolvePath(path string) string {
	if p, err := filepath.EvalSymlinks(path); err == nil {
		path = p
	}
	if p, err := filepath.Abs(path); err == nil {
		path = p
	}
	return path
}

// stat returns the system data of path, and does not follow a symlink.
func (w *folderWalk) stat(path string) (*syscall.Stat_t, bool) {
	info, err := w.lstat(path)
	if err != nil {
		return nil, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return st, ok
}

// entry adds an entry with the name and measures path into it.
func (w *folderWalk) entry(name, path string) {
	w.mu.Lock()
	w.entries = append(w.entries, diskEntry{Name: name})
	w.mu.Unlock()
	w.measure(path)
}

// measure adds the used blocks of path and of its children to the last entry.
func (w *folderWalk) measure(path string) {
	if w.stop.Load() {
		return
	}
	st, ok := w.stat(path)
	// Another device is a mounted folder.
	if !ok || uint64(st.Dev) != w.dev {
		return
	}
	// lstat reports a symlink as no folder, so the walk follows no symlink.
	dir := st.Mode&syscall.S_IFMT == syscall.S_IFDIR
	if !dir && uint64(st.Nlink) > 1 {
		key := [2]uint64{uint64(st.Dev), uint64(st.Ino)}
		if w.seen[key] {
			return
		}
		w.seen[key] = true
	}
	w.mu.Lock()
	w.entries[len(w.entries)-1].Bytes += uint64(st.Blocks) * 512
	w.mu.Unlock()
	if !dir {
		return
	}
	children, _ := os.ReadDir(path)
	for _, c := range children {
		w.measure(filepath.Join(path, c.Name()))
	}
}
