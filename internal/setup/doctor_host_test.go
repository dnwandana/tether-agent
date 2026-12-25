package setup

import (
	"math"
	"path/filepath"
	"strings"
	"testing"
)

// With no hook, checkDisk reads the real file system. A data folder that is missing uses its
// nearest parent.
func TestCheckDiskReadsTheFileSystem(t *testing.T) {
	d := &Doctor{DataDir: filepath.Join(t.TempDir(), "missing", "data")}
	if c := d.checkDisk(0); c.Status != StatusOK || !strings.Contains(c.Detail, " GB free in ") {
		t.Fatal(c)
	}
	if c := d.checkDisk(math.MaxUint64); c.Status != StatusWarn || c.Next == "" {
		t.Fatal(c)
	}
}
