package skills

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCopyMissingOnce(t *testing.T) {
	d := t.TempDir()
	c, err := CopyMissing(d)
	if err != nil || !slices.Contains(c, "tether-self") {
		t.Fatal(c, err)
	}
	if err := os.WriteFile(filepath.Join(d, "tether-self/SKILL.md"), []byte("edited"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _ = CopyMissing(d)
	if len(c) != 0 {
		t.Fatal("no overwrite")
	}
	if b, _ := os.ReadFile(filepath.Join(d, "tether-self/SKILL.md")); string(b) != "edited" {
		t.Fatal()
	}
}

func TestCopyMissingCreatesDir(t *testing.T) {
	d := filepath.Join(t.TempDir(), "data", "skills")
	c, err := CopyMissing(d)
	if err != nil || len(c) != len(BootstrapNames()) {
		t.Fatal(c, err)
	}
	sk, warns, err := Load(d, nil, true)
	if err != nil || len(warns) != 0 || len(sk) != len(BootstrapNames()) {
		t.Fatal(sk, warns, err)
	}
	for _, s := range sk {
		if s.Trust != TrustBuiltin {
			t.Fatalf("%s: %s", s.Name, s.Trust)
		}
	}
}

func TestResetRestores(t *testing.T) {
	d := t.TempDir()
	if _, err := CopyMissing(d); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(d, "tether-self", "SKILL.md")
	if err := os.WriteFile(p, []byte("edited"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Reset(d, "tether-self"); err != nil {
		t.Fatal(err)
	}
	want, _ := bootstrapFS.ReadFile("bootstrap/tether-self/SKILL.md")
	if got, _ := os.ReadFile(p); string(got) != string(want) {
		t.Fatal("not restored")
	}
	if err := Reset(d, "nope"); err == nil {
		t.Fatal("unknown name must fail")
	}
	if err := Reset(d, "../x"); err == nil {
		t.Fatal("bad name must fail")
	}
}

func TestResetWhenMissing(t *testing.T) {
	d := t.TempDir()
	if err := Reset(d, "tether-self"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d, "tether-self", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
}

func TestTetherSelfCoversKeyPoints(t *testing.T) {
	b, _ := bootstrapFS.ReadFile("bootstrap/tether-self/SKILL.md")
	s := string(b)
	for _, must := range []string{"name: tether-self", "curl -sS -w '\\n%{http_code}'", "--data @", "pdftotext", "use the browser tools",
		"toolsets", "compaction", "cronjob", "no_agent", "delegate_task", "approval",
		// The facts must match the config defaults.
		"50%", "first 3", "last 20", "600", "5"} {
		if !strings.Contains(s, must) {
			t.Fatal("missing", must)
		}
	}
	if !strings.Contains(s, "description: Tether Agent's own manual. Use when") {
		t.Fatal("description style")
	}
}

func TestAllThreeBootstrapSkills(t *testing.T) {
	if !reflect.DeepEqual(BootstrapNames(), []string{"tether-memory", "tether-self", "tether-skills"}) {
		t.Fatal(BootstrapNames())
	}
}

func TestTetherSkillsTeachesScriptPattern(t *testing.T) {
	b, _ := bootstrapFS.ReadFile("bootstrap/tether-skills/SKILL.md")
	s := string(b)
	for _, must := range []string{"name: tether-skills", "description:", "Use when", "references/", "~/.tether/scripts/", "required_environment_variables", "one rule for each lesson"} {
		if !strings.Contains(s, must) {
			t.Fatal(must)
		}
	}
}

func TestTetherMemoryLimits(t *testing.T) {
	b, _ := bootstrapFS.ReadFile("bootstrap/tether-memory/SKILL.md")
	s := string(b)
	for _, must := range []string{"2,200", "1,375", "memory.md", "user_profile.md", "skill"} {
		if !strings.Contains(s, must) {
			t.Fatal(must)
		}
	}
}

func TestTetherMemoryNotes(t *testing.T) {
	b, _ := bootstrapFS.ReadFile("bootstrap/tether-memory/SKILL.md")
	s := string(b)
	for _, must := range []string{"when a fact does not fit in a memory file", "your own facts",
		"inbox-memory", "inbox-user", "`topic`", "`search`", "`read`", "MEMORY TOPICS", "4,000"} {
		if !strings.Contains(s, must) {
			t.Error("missing", must)
		}
	}
	for _, old := range []string{"an `add` is refused", "when a memory file is full", "your own notes", "merge entries"} {
		if strings.Contains(s, old) {
			t.Error("old rule", old)
		}
	}
}

func TestTetherSelfNamesNotesFolder(t *testing.T) {
	b, _ := bootstrapFS.ReadFile("bootstrap/tether-self/SKILL.md")
	if !strings.Contains(string(b), "the memory notes in `notes/`") {
		t.Fatal("tether-self does not name the memory/notes/ folder")
	}
}

// TestBootstrapSkillsPassOwnGuardAnyway scans every embedded file. The
// bootstrap skills are never scanned at run time, but clean examples teach
// the model to write skills that pass the guard.
func TestBootstrapSkillsPassOwnGuardAnyway(t *testing.T) {
	for _, name := range BootstrapNames() {
		files := map[string]string{}
		err := fs.WalkDir(bootstrapFS, "bootstrap/"+name, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := bootstrapFS.ReadFile(p)
			files[p] = string(b)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		r := Scan(files)
		if r.Verdict == VerdictDangerous {
			t.Errorf("%s: %s", name, FormatFindings(r))
		}
		for _, f := range r.Findings {
			if f.Severity == SevCritical || f.Severity == SevHigh {
				t.Errorf("%s: keep the examples clean: %s", name, FormatFindings(r))
				break
			}
		}
	}
}

func TestTetherSkillsFourSections(t *testing.T) {
	b, _ := bootstrapFS.ReadFile("bootstrap/tether-skills/SKILL.md")
	s := string(b)
	order := []string{"`## When to Use`", "`## Procedure`", "`## Pitfalls`", "`## Verification`"}
	last := -1
	for _, h := range order {
		i := strings.Index(s, h)
		if i < 0 || i < last {
			t.Fatalf("missing or out of order: %s", h)
		}
		last = i
	}
	if !strings.Contains(s, "Keep SKILL.md short. Put long material in references/.") {
		t.Fatal("the short-body rule is gone")
	}
}

func TestTetherMemoryRuleTarget(t *testing.T) {
	b, _ := bootstrapFS.ReadFile("bootstrap/tether-memory/SKILL.md")
	s := string(b)
	for _, must := range []string{"rules.md (target `rule`)", "1,000", "`quote`", "`until`",
		"`move`", "Give a snapshot an `until` date.", "Read the similar entries in the result of an add.",
		"When a fact changes, use `replace`.", "Held for the owner"} {
		if !strings.Contains(s, must) {
			t.Error("missing", must)
		}
	}
}

func TestTetherSelfNamesRulesAndCurator(t *testing.T) {
	b, err := bootstrapFS.ReadFile("bootstrap/tether-self/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"memory.rules_char_limit", "skills.curator.enabled", "/skills restore"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("tether-self does not name %q", want)
		}
	}
}

func TestResetWaitsForSkillsLock(t *testing.T) {
	d := t.TempDir()
	release, err := LockSkills(d)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- Reset(d, "tether-self") }()
	select {
	case err := <-done:
		t.Fatalf("Reset did not wait for LockSkills: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d, "tether-self", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
}

func TestWriteFileAtomicKeepsRules(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "SKILL.md")
	if err := writeFileAtomic(p, []byte("x")); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	left, _ := filepath.Glob(filepath.Join(dir, ".tmp-SKILL.md-*"))
	if st.Mode().Perm() != 0o600 || len(left) != 0 {
		t.Fatal(st.Mode(), left)
	}
	if err := writeFileAtomic(filepath.Join(dir, "missing", "SKILL.md"), nil); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("no folder is made:", err)
	}
}
