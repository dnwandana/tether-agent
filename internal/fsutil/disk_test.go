package fsutil

import (
	"path/filepath"
	"syscall"
	"testing"
)

func TestDiskSpace(t *testing.T) {
	dir := t.TempDir()
	free, total, err := DiskSpace(dir)
	if err != nil {
		t.Fatal(err)
	}
	if free == 0 || total == 0 || free > total {
		t.Fatalf("free %d, total %d", free, total)
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		t.Fatal(err)
	}
	if want := uint64(st.Blocks) * uint64(st.Bsize); total != want {
		t.Fatalf("total %d, want %d", total, want)
	}
	if free, total, err := DiskSpace(filepath.Join(dir, "missing")); err == nil || free != 0 || total != 0 {
		t.Fatalf("a missing folder gives an error and zeros: %d %d %v", free, total, err)
	}
}
