package gateway

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/skills"
)

// curatorTestConfig returns the default curator config with the curator on, so a test
// curator has no zero limit.
func curatorTestConfig() config.CuratorConfig {
	cfg := config.Default().Skills.Curator
	cfg.Enabled = true
	return cfg
}

func TestCuratorCardText(t *testing.T) {
	got := CuratorCardText(skills.CuratorReport{
		Archived: []skills.Flag{{Name: "graphkb-lightrag"}, {Name: "test-probe-not-real"}},
		Stale:    []string{"a", "b", "c", "d", "e", "f"}, Kept: 2, SkippedBundled: 3, SkippedHub: 9,
		StaleAfterDays: 14, ArchiveAfterDays: 30})
	want := "🗂 Skill curator\nArchived (no read in 30 days):\n• " + EscapeMarkdown("graphkb-lightrag") +
		"\n• " + EscapeMarkdown("test-probe-not-real") +
		"\nStale (no read in 14 days): 6 skills. /skills stale\nKept: 2 · Skipped: 3 bundled, 9 from the hub"
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestCuratorCardTextOneStaleNoArchive(t *testing.T) {
	got := CuratorCardText(skills.CuratorReport{Stale: []string{"a"}, StaleAfterDays: 14, ArchiveAfterDays: 30})
	if !strings.Contains(got, "Stale (no read in 14 days): 1 skill. /skills stale") || strings.Contains(got, "Archived") {
		t.Fatal(got)
	}
	none := CuratorCardText(skills.CuratorReport{})
	if strings.Contains(none, "Stale") || !strings.HasSuffix(none, "Kept: 0 · Skipped: 0 bundled, 0 from the hub") {
		t.Fatal(none)
	}
}

func TestSkillsCommandFields(t *testing.T) {
	cmd, ok := Commands()["skills"]
	if !ok || !cmd.WhileBusy || cmd.MemberOK {
		t.Fatalf("%+v", cmd)
	}
}

// saStore is a skills.CuratorStore over maps.
type saStore struct {
	flags    map[string]skills.Flag
	activity map[string]time.Time
	next     int64
}

func (s *saStore) Flags(context.Context) (map[string]skills.Flag, error) {
	return maps.Clone(s.flags), nil
}

func (s *saStore) SaveFlag(_ context.Context, f skills.Flag) (skills.Flag, error) {
	if f.ID == 0 {
		s.next++
		f.ID = s.next
	}
	s.flags[f.Name] = f
	return f, nil
}

func (s *saStore) LastActivity(_ context.Context, name string) (time.Time, bool, error) {
	t, ok := s.activity[name]
	return t, ok, nil
}
func (s *saStore) Backfill(context.Context) error                   { return nil }
func (s *saStore) LastRun(context.Context) (time.Time, bool, error) { return time.Time{}, false, nil }
func (s *saStore) SetLastRun(context.Context, time.Time) error      { return nil }

// saCopies is a skills.CopyRecorder over a slice.
type saCopies struct{ rows []skills.Copy }

func (r *saCopies) AddCopy(c skills.Copy) (skills.Copy, error) {
	c.ID = int64(len(r.rows) + 1)
	c.Stamp = "ab12"
	if c.Action != "create" {
		c.Path = fmt.Sprintf(".history/%d", c.ID)
	}
	r.rows = append(r.rows, c)
	return c, nil
}
func (r *saCopies) FinishCopy(id int64, h string) error { r.rows[id-1].HashAfter = h; return nil }
func (r *saCopies) GetCopy(id int64) (skills.Copy, error) {
	if id < 1 || int(id) > len(r.rows) {
		return skills.Copy{}, fmt.Errorf("no copy %d", id)
	}
	return r.rows[id-1], nil
}
func (r *saCopies) ListCopies(string, int) ([]skills.Copy, error) { return r.rows, nil }
func (r *saCopies) ListCopiesPage(offset, limit int) ([]skills.Copy, error) {
	var out []skills.Copy
	for i := len(r.rows) - 1 - max(offset, 0); i >= 0 && len(out) < limit; i-- {
		out = append(out, r.rows[i])
	}
	return out, nil
}
func (r *saCopies) MarkCopyUndone(id, undoID int64) error          { r.rows[id-1].UndoneBy = undoID; return nil }
func (r *saCopies) PruneCopies(string, int) ([]skills.Copy, error) { return nil, nil }

var saNow = time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

type saEnv struct {
	c       *CommandCtx
	sent    *[]Reply
	store   *saStore
	copies  *saCopies
	dir     string
	refresh int
}

const saSkillMD = "---\nname: demo\ndescription: Demo. Use when testing.\n---\n# Steps\n1. build\n"

func saSkill(t *testing.T, dir, rel, name string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: " + name + "\ndescription: test skill " + name + "\n---\nbody\n"
	if err := os.WriteFile(filepath.Join(p, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newSAEnv(t *testing.T, interactive bool) *saEnv {
	t.Helper()
	e := &saEnv{store: &saStore{flags: map[string]skills.Flag{}, activity: map[string]time.Time{}}, copies: &saCopies{}}
	e.dir = filepath.Join(t.TempDir(), "skills")
	if interactive {
		e.c, e.sent = interactiveCtx(t)
	} else {
		c, out := cmdCtx(t, "cli:t")
		var sent []Reply
		c.Reply = func(s string) { sent = append(sent, Reply{Text: s}); _ = out }
		e.c, e.sent = c, &sent
	}
	e.c.Deps.Learn = &LearnDeps{
		Curator: &skills.Curator{Dir: e.dir, Store: e.store, Cfg: curatorTestConfig(),
			Now: func() time.Time { return saNow }},
		Skills:      &skills.Manager{Dir: e.dir, Copies: e.copies},
		Copies:      e.copies,
		RefreshMenu: func(context.Context) { e.refresh++ },
	}
	return e
}

func (e *saEnv) last(t *testing.T) Reply {
	t.Helper()
	return lastSent(t, e.sent)
}

func TestSkillsStale(t *testing.T) {
	e := newSAEnv(t, false)
	saSkill(t, e.dir, "demo", "demo")
	e.store.flags["demo"] = skills.Flag{ID: 1, Name: "demo", RelDir: "demo", FirstSeen: saNow.Add(-60 * 24 * time.Hour)}
	e.store.activity["demo"] = saNow.Add(-20 * 24 * time.Hour)
	run(t, e.c, "/skills")
	got := e.last(t).Text
	if !strings.HasPrefix(got, "🗂 **Skills that the curator checks**") || !strings.Contains(got, "demo · stale · last read Nov 6") {
		t.Fatal(got)
	}
	run(t, e.c, "/skills stale")
	if e.last(t).Text != got {
		t.Fatal(e.last(t).Text)
	}
}

func TestSkillsStaleNone(t *testing.T) {
	e := newSAEnv(t, false)
	run(t, e.c, "/skills stale")
	if e.last(t).Text != "No skill is a curator candidate." {
		t.Fatal(e.last(t).Text)
	}
}

func TestSkillsKeepUnkeep(t *testing.T) {
	e := newSAEnv(t, false)
	saSkill(t, e.dir, "demo", "demo")
	run(t, e.c, "/skills keep demo")
	if e.last(t).Text != "✓ Kept demo. The curator never archives it." || !e.store.flags["demo"].Kept {
		t.Fatal(e.last(t).Text, e.store.flags)
	}
	run(t, e.c, "/skills unkeep demo")
	if e.last(t).Text != "demo is not kept now. The curator can archive it." || e.store.flags["demo"].Kept {
		t.Fatal(e.last(t).Text, e.store.flags)
	}
}

func saArchive(t *testing.T, e *saEnv, name string) {
	t.Helper()
	saSkill(t, e.dir, name, name)
	e.store.flags[name] = skills.Flag{ID: 7, Name: name, RelDir: name, FirstSeen: saNow.Add(-60 * 24 * time.Hour)}
	e.store.activity[name] = saNow.Add(-40 * 24 * time.Hour)
	rep, _, err := e.c.Deps.Learn.Curator.Run(context.Background(), true, time.Time{})
	if err != nil || len(rep.Archived) != 1 {
		t.Fatalf("err=%v rep=%+v", err, rep)
	}
}

func TestSkillsArchivedAndRestore(t *testing.T) {
	e := newSAEnv(t, true)
	saArchive(t, e, "old-one")
	run(t, e.c, "/skills archived")
	r := e.last(t)
	if !strings.HasPrefix(r.Text, "🗂 **Archived skills**") || !strings.Contains(r.Text, "old-one · archived Nov 26 · old-one") {
		t.Fatal(r.Text)
	}
	if len(r.Buttons) != 1 || r.Buttons[0][0] != (Button{Text: "↩ Restore old-one", Data: "/skills restore old-one"}) {
		t.Fatalf("%+v", r.Buttons)
	}
	run(t, e.c, "/skills restore old-one")
	if e.last(t).Text != "↩ Restored old-one. It loads in new sessions." || e.refresh != 1 {
		t.Fatal(e.last(t).Text, e.refresh)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "old-one", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	run(t, e.c, "/skills archived")
	if e.last(t).Text != "No skill is archived." {
		t.Fatal(e.last(t).Text)
	}
}

func TestSkillsArchivedCLI(t *testing.T) {
	e := newSAEnv(t, false)
	saArchive(t, e, "old-one")
	run(t, e.c, "/skills archived")
	if !strings.Contains(e.last(t).Text, "Restore: /skills restore old-one") {
		t.Fatal(e.last(t).Text)
	}
}

func saLogEnv(t *testing.T, interactive bool) *saEnv {
	t.Helper()
	e := newSAEnv(t, interactive)
	if _, err := e.c.Deps.Learn.Skills.Create(skills.Origin{Source: "chat"}, "demo", saSkillMD); err != nil {
		t.Fatal(err)
	}
	if _, err := e.c.Deps.Learn.Skills.Patch(skills.Origin{Source: "chat"}, "demo", "1. build", "1. make"); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestSkillsLogAndUndo(t *testing.T) {
	e := saLogEnv(t, true)
	run(t, e.c, "/skills log")
	r := e.last(t)
	if !strings.Contains(r.Text, "· chat · patch · demo · copy 2") {
		t.Fatal(r.Text)
	}
	var found bool
	for _, row := range r.Buttons {
		if row[0] == (Button{Text: "↩ Undo 1", Data: "/skills undo 2.ab12"}) {
			found = true
		}
	}
	if !found {
		t.Fatalf("%+v", r.Buttons)
	}
	run(t, e.c, "/skills undo 2.ab12")
	if e.last(t).Text != "↩ Undone. The skill before the change is back." || e.refresh != 1 {
		t.Fatal(e.last(t).Text, e.refresh)
	}
	b, _ := os.ReadFile(filepath.Join(e.dir, "demo", "SKILL.md"))
	if string(b) != saSkillMD {
		t.Fatalf("%q", b)
	}
	run(t, e.c, "/skills undo 2.ab12")
	if e.last(t).Text != "This change is undone already." {
		t.Fatal(e.last(t).Text)
	}
}

func TestSkillsLogCLI(t *testing.T) {
	e := saLogEnv(t, false)
	run(t, e.c, "/skills log")
	if !strings.Contains(e.last(t).Text, "Undo 1: /skills undo 2.ab12") && !strings.Contains(e.last(t).Text, "/skills undo 2.ab12") {
		t.Fatal(e.last(t).Text)
	}
}

func TestSkillsUndoBadStamp(t *testing.T) {
	e := saLogEnv(t, false)
	path := filepath.Join(e.dir, "demo", "SKILL.md")
	before, _ := os.ReadFile(path)
	run(t, e.c, "/skills undo 2.0000")
	if e.last(t).Text != "This button is too old." {
		t.Fatal(e.last(t).Text)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("the skill changed")
	}
}

func TestSkillsUndoChanged(t *testing.T) {
	e := saLogEnv(t, false)
	if _, err := e.c.Deps.Learn.Skills.Patch(skills.Origin{Source: "chat"}, "demo", "1. make", "1. ship"); err != nil {
		t.Fatal(err)
	}
	run(t, e.c, "/skills undo 2.ab12")
	if e.last(t).Text != "The skill changed after this copy. Nothing was changed. Use /skills log." {
		t.Fatal(e.last(t).Text)
	}
}

func TestSkillsNotAvailable(t *testing.T) {
	c, out := cmdCtx(t, "cli:t")
	run(t, c, "/skills")
	if !strings.Contains(out.String(), "Skill commands are not available here.") {
		t.Fatal(out)
	}
	c.Deps.Learn = &LearnDeps{}
	out.Reset()
	run(t, c, "/skills stale")
	if !strings.Contains(out.String(), "Skill commands are not available here.") {
		t.Fatal(out)
	}
}

func TestSkillsUsage(t *testing.T) {
	e := newSAEnv(t, false)
	for _, in := range []string{"/skills bogus", "/skills keep", "/skills undo nope", "/skills stale extra"} {
		run(t, e.c, in)
		if !strings.HasPrefix(e.last(t).Text, "Use /skills stale, /skills archived") {
			t.Fatal(in, e.last(t).Text)
		}
	}
}

func TestSkillsActionsFit(t *testing.T) {
	if n := len("/skills log 99999999999999999999"); n > ActionMaxBytes {
		t.Fatalf("log action is %d bytes", n)
	}
	if n := len("/skills undo 999999999.a3f1"); n > ActionMaxBytes {
		t.Fatalf("undo action is %d bytes", n)
	}
	e := newSAEnv(t, true)
	long := strings.Repeat("x", 40)
	saArchive(t, e, long)
	run(t, e.c, "/skills archived")
	r := e.last(t)
	if len(r.Buttons) != 0 || !strings.Contains(r.Text, EscapeMarkdown(long)) {
		t.Fatalf("%+v", r)
	}
}

// After an Undo and a Redo, the change is in the skill again, so the log offers its Undo again.
func TestSkillsLogUndoAfterRedo(t *testing.T) {
	e := saLogEnv(t, true)
	m := e.c.Deps.Learn.Skills
	if _, err := m.UndoCopy(skills.Origin{Source: "owner"}, 2, "ab12"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RedoCopy(skills.Origin{Source: "owner"}, 2, "ab12"); err != nil {
		t.Fatal(err)
	}
	run(t, e.c, "/skills log")
	for _, row := range e.last(t).Buttons {
		if row[0].Data == "/skills undo 2.ab12" {
			return
		}
	}
	t.Fatalf("no Undo for the redone change: %+v", e.last(t).Buttons)
}

// addCopies adds copies of the skills s01 to s<n>, oldest first. Their ids are 1 to n.
func (e *saEnv) addCopies(t *testing.T, n int) {
	t.Helper()
	for i := 1; i <= n; i++ {
		name := fmt.Sprintf("s%02d", i)
		if _, err := e.copies.AddCopy(skills.Copy{Name: name, RelDir: name, At: saNow, Action: "patch", Source: "review"}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSkillsLogPages(t *testing.T) {
	e := newSAEnv(t, true)
	e.addCopies(t, 25)
	run(t, e.c, "/skills log")
	r := e.last(t)
	if !strings.HasPrefix(r.Text, "Nov 26 12:00 · review · patch · s25 · copy 25") ||
		!strings.Contains(r.Text, "· s16 ·") || strings.Contains(r.Text, "· s15 ·") || r.Edit {
		t.Fatalf("%+v", r)
	}
	if len(r.Buttons) != 11 || r.Buttons[0][0] != (Button{Text: "↩ Undo 1", Data: "/skills undo 25.ab12"}) {
		t.Fatalf("%+v", r.Buttons)
	}
	wantLastRow(t, r, Button{Text: "More ›", Data: "/skills log 2"})

	run(t, e.c, "/skills log 2")
	r = e.last(t)
	if !strings.HasPrefix(r.Text, "🧩 **Skill log** (page 2)\nNov 26 12:00 · review · patch · s15 · copy 15") ||
		!strings.Contains(r.Text, "· s06 ·") || strings.Contains(r.Text, "· s05 ·") || strings.Contains(r.Text, "· s16 ·") || !r.Edit {
		t.Fatalf("%+v", r)
	}
	if len(r.Buttons) != 11 || r.Buttons[0][0] != (Button{Text: "↩ Undo 1", Data: "/skills undo 15.ab12"}) ||
		r.Buttons[9][0] != (Button{Text: "↩ Undo 10", Data: "/skills undo 6.ab12"}) {
		t.Fatalf("%+v", r.Buttons)
	}
	wantLastRow(t, r, Button{Text: "« Back", Data: "/skills log 1"}, Button{Text: "More ›", Data: "/skills log 3"})

	run(t, e.c, "/skills log 3")
	r = e.last(t)
	if !strings.HasPrefix(r.Text, "🧩 **Skill log** (page 3)\n") || !strings.Contains(r.Text, "· s01 ·") || len(r.Buttons) != 6 {
		t.Fatalf("%+v", r)
	}
	wantLastRow(t, r, Button{Text: "« Back", Data: "/skills log 2"})

	for _, in := range []string{"/skills log 4", "/skills log 9223372036854775807"} {
		run(t, e.c, in)
		if r := e.last(t); r.Text != "No more changes. Use /skills log." || !r.Edit {
			t.Fatalf("%s: %+v", in, r)
		}
	}
}

// More › needs an 11th row. A full page of 10 rows has no More ›.
func TestSkillsLogMoreNeedsEleventhRow(t *testing.T) {
	e := newSAEnv(t, true)
	e.addCopies(t, 10)
	run(t, e.c, "/skills log")
	if r := e.last(t); len(r.Buttons) != 10 || r.Buttons[9][0].Text != "↩ Undo 10" {
		t.Fatalf("%+v", r.Buttons)
	}
	e.addCopies(t, 1)
	run(t, e.c, "/skills log")
	wantLastRow(t, e.last(t), Button{Text: "More ›", Data: "/skills log 2"})
	run(t, e.c, "/skills log 2")
	r := e.last(t)
	if len(r.Buttons) != 2 || r.Buttons[0][0] != (Button{Text: "↩ Undo 1", Data: "/skills undo 1.ab12"}) {
		t.Fatalf("%+v", r.Buttons)
	}
	wantLastRow(t, r, Button{Text: "« Back", Data: "/skills log 1"})
}

func TestSkillsLogPagesCLI(t *testing.T) {
	e := newSAEnv(t, false)
	e.addCopies(t, 25)
	run(t, e.c, "/skills log")
	got := e.last(t).Text
	if !strings.Contains(got, "Undo 1: /skills undo 25.ab12") || !strings.Contains(got, "More: /skills log 2") ||
		strings.Contains(got, "Back:") {
		t.Fatal(got)
	}
	run(t, e.c, "/skills log 2")
	got = e.last(t).Text
	undo, back, more := strings.Index(got, "Undo 10: /skills undo 6.ab12"), strings.Index(got, "Back: /skills log 1"),
		strings.Index(got, "More: /skills log 3")
	if !strings.HasPrefix(got, "🧩 **Skill log** (page 2)\n") || undo < 0 || back < undo || more < back {
		t.Fatal(got)
	}
}

func TestSkillsLogBadPage(t *testing.T) {
	e := newSAEnv(t, false)
	e.addCopies(t, 3)
	for _, in := range []string{"/skills log x", "/skills log 0", "/skills log -1",
		"/skills log 99999999999999999999", "/skills log 2 3"} {
		run(t, e.c, in)
		if got := e.last(t).Text; got != skillsUsage {
			t.Fatal(in, got)
		}
	}
	if !strings.Contains(skillsUsage, "/skills log [page]") {
		t.Fatal(skillsUsage)
	}
}
