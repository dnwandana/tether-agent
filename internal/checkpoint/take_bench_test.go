package checkpoint_test

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/dnwandana/tether-agent/internal/checkpoint"
	"github.com/dnwandana/tether-agent/internal/config"
)

const (
	takeFiles    = 5000
	takeFileSize = 4096
)

type takeFixture struct {
	m       *checkpoint.Manager
	project string
}

// takeContent returns takeFileSize bytes that hold the path and a version number, so two
// files are never the same blob.
func takeContent(path string, version int) []byte {
	b := make([]byte, 0, takeFileSize)
	line := fmt.Sprintf("%s v%d\n", path, version)
	for len(b) < takeFileSize {
		b = append(b, line...)
	}
	return b[:takeFileSize]
}

func takePath(project string, i int) string {
	i %= takeFiles
	return filepath.Join(project, fmt.Sprintf("d%02d", i/100), fmt.Sprintf("f%03d.txt", i%100))
}

func newTakeFixture(tb testing.TB) *takeFixture {
	tb.Helper()
	if err := checkpoint.CheckGit(context.Background(), "git"); err != nil {
		tb.Skip("git 2.32 or later is not installed")
	}
	root, err := filepath.EvalSymlinks(tb.TempDir())
	if err != nil {
		tb.Fatal(err)
	}
	home := filepath.Join(root, "home")
	data := filepath.Join(home, ".tether")
	tmp := filepath.Join(root, "tmp")
	for _, d := range []string{data, tmp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			tb.Fatal(err)
		}
	}
	project := filepath.Join(home, "work", "bench")
	if err := os.MkdirAll(project, 0o755); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "go.mod"), []byte("module bench\n"), 0o644); err != nil {
		tb.Fatal(err)
	}
	for i := range takeFiles {
		p := takePath(project, i)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			tb.Fatal(err)
		}
		if err := os.WriteFile(p, takeContent(p, 0), 0o644); err != nil {
			tb.Fatal(err)
		}
	}
	cfg := config.Default().Checkpoints
	cfg.Enabled = true
	m := checkpoint.New(checkpoint.Options{
		Cfg:     cfg,
		DataDir: data,
		Home:    home,
		TempDir: tmp,
		Log:     slog.New(slog.DiscardHandler),
	})
	return &takeFixture{m: m, project: project}
}

// touch writes new content of 4,096 bytes to the file number i % 5000.
func (f *takeFixture) touch(tb testing.TB, i int) {
	tb.Helper()
	p := takePath(f.project, i)
	if err := os.WriteFile(p, takeContent(p, i+1), 0o644); err != nil {
		tb.Fatal(err)
	}
}

// BenchmarkCheckpointTake times only Take. The warm-up take makes the store and the first
// full snapshot. The file change and BeginTurn run with the timer stopped.
func BenchmarkCheckpointTake(b *testing.B) {
	f := newTakeFixture(b)
	ctx := context.Background()
	if err := f.m.Take(ctx, f.m.BeginTurn("bench", "warm-up"), f.project); err != nil {
		b.Fatal(err)
	}
	for i := 0; b.Loop(); i++ {
		b.StopTimer()
		f.touch(b, i)
		id := f.m.BeginTurn("bench", "bench")
		b.StartTimer()
		if err := f.m.Take(ctx, id, f.project); err != nil {
			b.Fatal(err)
		}
	}
}

// TestCheckpointBenchFixture checks the project of the benchmark: 5,000 files of 4 KB, and
// one take that makes one checkpoint.
func TestCheckpointBenchFixture(t *testing.T) {
	f := newTakeFixture(t)
	n := 0
	err := filepath.WalkDir(f.project, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == "go.mod" {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() != 4096 {
			t.Errorf("%s: size %d, want 4096", path, info.Size())
		}
		n++
		return nil
	})
	if err != nil || n != 5000 {
		t.Fatalf("want 5000 files, got %d (%v)", n, err)
	}
	id := f.m.BeginTurn("bench", "bench")
	if err := f.m.Take(context.Background(), id, f.project); err != nil {
		t.Fatal(err)
	}
	// Files counts the files that the turn changed, and EndTurn sets it. The turn changes
	// each file, so the count shows that the take stored the 5,000 files.
	for i := range takeFiles {
		f.touch(t, i)
	}
	f.m.EndTurn(context.Background(), id)
	list, err := f.m.List([]string{"bench"}, 5)
	if err != nil || len(list) != 1 || list[0].Files < 5000 {
		t.Fatalf("want one checkpoint of 5000 files or more, got %+v (%v)", list, err)
	}
}
