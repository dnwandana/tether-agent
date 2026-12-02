package checkpoint

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestList(t *testing.T) {
	m, te := newTestManager(t, nil)
	mk := func(c, session, kind string, min int) Meta {
		x := Meta{Hash: strings.Repeat(c, 40), Project: "/p/app", SessionID: session, Label: "turn " + c,
			Kind: kind, At: te.Now.Add(time.Duration(min) * time.Minute), Files: min}
		if err := m.writeMeta(x); err != nil {
			t.Fatal(err)
		}
		return x
	}
	a := mk("a", "s1", kindTurn, 1)
	b := mk("b", "s2", kindTurn, 2)
	c := mk("c", "s1", kindTurn, 3)
	mk("d", "s1", kindBeforeRollback, 4)
	mk("e", "s3", kindTurn, 5)
	got, err := m.List([]string{"s1"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []Checkpoint{
		{Hash: c.Hash, Project: "/p/app", Label: "turn c", SessionID: "s1", Kind: kindTurn, At: c.At, Files: 3},
		{Hash: a.Hash, Project: "/p/app", Label: "turn a", SessionID: "s1", Kind: kindTurn, At: a.At, Files: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	got, _ = m.List([]string{"s1", "s2"}, 2)
	if len(got) != 2 || got[0].Hash != c.Hash || got[1].Hash != b.Hash {
		t.Fatalf("got %+v", got)
	}
	if got, _ := m.List(nil, 10); len(got) != 0 {
		t.Fatalf("no session must give no rows, got %+v", got)
	}
}

// TestPreviewAfterSnapshot: a file that the owner changed after the turn stays, also a new
// file. A file that only the turn changed goes back.
func TestPreviewAfterSnapshot(t *testing.T) {
	m, te := newTestManager(t, nil)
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
	p, err := m.Preview(ctx, all[0].Hash[:7])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.Restore, []string{"a.txt"}) || !reflect.DeepEqual(p.Keep, []string{"b.txt", "d.txt"}) ||
		p.Source != "after snapshot" || p.Hash != all[0].Hash || p.Project != app || p.Label != "fix the tests" {
		t.Fatalf("preview = %+v", p)
	}
}

// TestPreviewNextCheckpoint: with no "after" snapshot (a crash), the next checkpoint of the
// project marks the state after the turn.
func TestPreviewNextCheckpoint(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"a.txt": "a1\n", "b.txt": "b1\n", "c.txt": "c1\n"})
	if err := m.Take(ctx, m.BeginTurn("s1", "first"), app); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(app, "a.txt"), "a2\n") // the first turn; no EndTurn
	writeFile(t, filepath.Join(app, "b.txt"), "b2\n") // the owner, between the turns
	te.Now = te.Now.Add(time.Minute)
	id2 := m.BeginTurn("s1", "second")
	if err := m.Take(ctx, id2, app); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(app, "c.txt"), "c2\n")
	m.EndTurn(ctx, id2)
	all, _ := m.allMeta()
	p, err := m.Preview(ctx, all[0].Hash)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.Restore, []string{"a.txt", "b.txt"}) || !reflect.DeepEqual(p.Keep, []string{"c.txt"}) ||
		p.Source != "next checkpoint" {
		t.Fatalf("preview = %+v", p)
	}
}

// TestPreviewFileTimes: with no "after" snapshot and no next checkpoint, a file whose
// modification time is later than LastTouch stays. A removed file goes back.
func TestPreviewFileTimes(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"a.txt": "a1\n", "b.txt": "b1\n", "c.txt": "c1\n"})
	if err := m.Take(ctx, m.BeginTurn("s1", "crash"), app); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(app, "a.txt"), "a2\n")
	writeFile(t, filepath.Join(app, "b.txt"), "b2\n")
	os.Remove(filepath.Join(app, "c.txt"))
	if err := os.Chtimes(filepath.Join(app, "a.txt"), te.Now, te.Now); err != nil {
		t.Fatal(err)
	}
	later := te.Now.Add(time.Hour)
	if err := os.Chtimes(filepath.Join(app, "b.txt"), later, later); err != nil {
		t.Fatal(err)
	}
	all, _ := m.allMeta()
	p, err := m.Preview(ctx, all[0].Hash)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.Restore, []string{"a.txt", "c.txt"}) || !reflect.DeepEqual(p.Keep, []string{"b.txt"}) ||
		p.Source != "file times" {
		t.Fatalf("preview = %+v", p)
	}
}

func TestPreviewBadHash(t *testing.T) {
	m, te := newTestManager(t, nil)
	for _, h := range []string{strings.Repeat("a", 7) + strings.Repeat("b", 33), strings.Repeat("a", 7) + strings.Repeat("c", 33)} {
		if err := m.writeMeta(Meta{Hash: h, Project: te.Home, SessionID: "s1", Kind: kindTurn, At: te.Now}); err != nil {
			t.Fatal(err)
		}
	}
	for _, h := range []string{"", "abc", "ABCDEF1", "zzzzzzz", "0000000", "aaaaaaa", strings.Repeat("a", 41), "../../x"} {
		if _, err := m.Preview(context.Background(), h); !errors.Is(err, ErrNoCheckpoint) {
			t.Errorf("%q: got %v, want ErrNoCheckpoint", h, err)
		}
	}
	if ErrNoCheckpoint.Error() != "checkpoints: no such checkpoint" {
		t.Fatal(ErrNoCheckpoint)
	}
}

func TestPreviewProjectGone(t *testing.T) {
	m, te := newTestManager(t, nil)
	ctx := context.Background()
	app := newProject(t, te, "app", map[string]string{"a.txt": "a1\n"})
	if err := m.Take(ctx, m.BeginTurn("s1", "x"), app); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(app); err != nil {
		t.Fatal(err)
	}
	all, _ := m.allMeta()
	_, err := m.Preview(ctx, all[0].Hash)
	if err == nil || !strings.Contains(err.Error(), app) {
		t.Fatalf("got %v, want an error that names %s", err, app)
	}
}
