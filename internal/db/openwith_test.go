package db

import (
	"context"
	"database/sql/driver"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// pragmasOf returns the pragmas that OpenWith must keep the same as Open.
func pragmasOf(t *testing.T, d *DB) (busy int, mode string, fk, sync int) {
	t.Helper()
	for q, dst := range map[string]any{
		"PRAGMA busy_timeout": &busy, "PRAGMA journal_mode": &mode,
		"PRAGMA foreign_keys": &fk, "PRAGMA synchronous": &sync,
	} {
		if err := d.QueryRow(q).Scan(dst); err != nil {
			t.Fatal(q, err)
		}
	}
	return
}

func TestOpenWithZeroOptionsMatchesOpen(t *testing.T) {
	a, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := OpenWith(filepath.Join(t.TempDir(), "state.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ab, am, af, as := pragmasOf(t, a)
	bb, bm, bf, bs := pragmasOf(t, b)
	if ab != bb || am != bm || af != bf || as != bs {
		t.Fatalf("Open gives %d %s %d %d, OpenWith gives %d %s %d %d", ab, am, af, as, bb, bm, bf, bs)
	}
	if bb != 5000 || bm != "wal" || bf != 1 {
		t.Fatalf("the default pragmas changed: %d %s %d", bb, bm, bf)
	}
	v, err := b.SchemaVersion(context.Background())
	if err != nil || v != LatestVersion() {
		t.Fatalf("OpenWith must apply the migrations: version %d, %v", v, err)
	}
}

func TestOpenWithPragmas(t *testing.T) {
	d, err := OpenWith(filepath.Join(t.TempDir(), "state.db"), Options{Pragmas: []string{"synchronous(OFF)"}})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	busy, mode, fk, sync := pragmasOf(t, d)
	if sync != 0 {
		t.Fatalf("synchronous is %d, want 0 (OFF)", sync)
	}
	if busy != 5000 || mode != "wal" || fk != 1 {
		t.Fatalf("an extra pragma must not remove a default pragma: %d %s %d", busy, mode, fk)
	}
}

// connectCounter counts the Connect calls of the connector that it wraps.
type connectCounter struct {
	driver.Connector
	n *atomic.Int64
}

func (c connectCounter) Connect(ctx context.Context) (driver.Conn, error) {
	c.n.Add(1)
	return c.Connector.Connect(ctx)
}

func TestOpenWithWrap(t *testing.T) {
	var n atomic.Int64
	wrap := func(base driver.Connector) driver.Connector { return connectCounter{Connector: base, n: &n} }
	d, err := OpenWith(filepath.Join(t.TempDir(), "state.db"), Options{Wrap: wrap})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if n.Load() < 1 {
		t.Fatal("OpenWith must open each connection through Wrap")
	}
	v, err := d.SchemaVersion(context.Background())
	if err != nil || v != LatestVersion() {
		t.Fatalf("version %d, %v", v, err)
	}
}

func TestOpenWithRejectsQuestionMark(t *testing.T) {
	if _, err := OpenWith(filepath.Join(t.TempDir(), "a?b.db"), Options{}); err == nil {
		t.Fatal("a path with '?' must fail, like Open")
	}
}
