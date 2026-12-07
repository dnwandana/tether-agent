package update

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// statePath returns the path of a file in the update folder of data.
func statePath(data, name string) string { return filepath.Join(StateDir(data), name) }

// exists reports whether path exists.
func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// putState writes text to a file in the update folder of data.
func putState(t *testing.T, data, name, text string) {
	t.Helper()
	if err := os.MkdirAll(StateDir(data), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath(data, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestValidVersion(t *testing.T) {
	for _, v := range []string{"0.27.0", "v0.27.0", "1.2.3-rc.4", "v10.20.30-rc.12"} {
		if !ValidVersion(v) {
			t.Errorf("%q must be valid", v)
		}
	}
	for _, v := range []string{"", "dev", "0.27", "0.27.0.1", "v0.27.0-beta", "0.27.0-rc.", "0.27.0 ",
		"../0.27.0", "0.27.0\n", "vv0.27.0", "0.27.0; rm -rf ~"} {
		if ValidVersion(v) {
			t.Errorf("%q must be invalid", v)
		}
	}
}

func TestProbationWriteAndEnd(t *testing.T) {
	data := t.TempDir()
	p := Probation{From: "0.26.1", To: "0.27.0", At: 1764633600000}
	if err := WriteProbation(data, p); err != nil {
		t.Fatal(err)
	}
	if StateDir(data) != filepath.Join(data, "update") {
		t.Fatal(StateDir(data))
	}
	if fi, err := os.Stat(StateDir(data)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("folder mode %v, %v", fi.Mode(), err)
	}
	fi, err := os.Stat(statePath(data, "probation.json"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v, %v", fi.Mode(), err)
	}
	b, _ := os.ReadFile(statePath(data, "probation.json"))
	var got Probation
	if err := json.Unmarshal(b, &got); err != nil || got != p {
		t.Fatalf("%s: %+v %v", b, got, err)
	}
	putState(t, data, "probation.count", "2\n")

	// A gateway of another version leaves the files.
	if ended, err := EndProbation(data, "0.26.1"); ended || err != nil {
		t.Fatal(ended, err)
	}
	if !exists(t, statePath(data, "probation.json")) || !exists(t, statePath(data, "probation.count")) {
		t.Fatal("another version must leave the files")
	}
	// The to version ends it, also with a v prefix.
	if ended, err := EndProbation(data, "v0.27.0"); !ended || err != nil {
		t.Fatal(ended, err)
	}
	if exists(t, statePath(data, "probation.json")) || exists(t, statePath(data, "probation.count")) {
		t.Fatal("the end must remove both files")
	}
	if ended, err := EndProbation(data, "0.27.0"); ended || err != nil {
		t.Fatal("no file:", ended, err)
	}
}

// TestWriteProbationResetsTheCount checks a second tether update while a probation is
// open: the new probation replaces the old one, and the count starts again.
func TestWriteProbationResetsTheCount(t *testing.T) {
	data := t.TempDir()
	if err := WriteProbation(data, Probation{From: "0.26.1", To: "0.27.0", At: 1}); err != nil {
		t.Fatal(err)
	}
	putState(t, data, "probation.count", "2\n")
	if err := WriteProbation(data, Probation{From: "0.27.0", To: "0.27.1", At: 2}); err != nil {
		t.Fatal(err)
	}
	if exists(t, statePath(data, "probation.count")) {
		t.Fatal("a new probation must remove probation.count, so the new release gets 3 fresh starts")
	}
	b, _ := os.ReadFile(statePath(data, "probation.json"))
	var got Probation
	if err := json.Unmarshal(b, &got); err != nil || got != (Probation{From: "0.27.0", To: "0.27.1", At: 2}) {
		t.Fatalf("%s: %+v %v", b, got, err)
	}
}

// TestWriteProbationRemovesTheSwapMarker checks that an old probation.swap cannot swap the
// new release back at the next start.
func TestWriteProbationRemovesTheSwapMarker(t *testing.T) {
	data := t.TempDir()
	putState(t, data, "probation.swap", `{"from":"0.26.1","to":"0.27.0","at":1}`)
	if err := WriteProbation(data, Probation{From: "0.27.0", To: "0.27.1", At: 2}); err != nil {
		t.Fatal(err)
	}
	if exists(t, statePath(data, "probation.swap")) {
		t.Fatal("a new probation must remove probation.swap")
	}
	if !exists(t, statePath(data, "probation.json")) {
		t.Fatal("no probation.json")
	}
}

// TestEndProbationRemovesTheSwapMarker checks that a gateway that runs removes an old
// probation.swap in each case, so a later start does not swap a good release back.
func TestEndProbationRemovesTheSwapMarker(t *testing.T) {
	const marker = `{"from":"0.26.1","to":"0.27.0","at":1}`
	for _, tc := range []struct {
		name, probation, version string
		ended, keepProbation     bool
	}{
		{"no probation file", "", "0.27.0", false, false},
		{"a probation of another version", `{"from":"0.27.0","to":"0.27.1","at":2}`, "0.27.0", false, true},
		{"the probation of this version", marker, "0.27.0", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := t.TempDir()
			putState(t, data, "probation.swap", marker)
			if tc.probation != "" {
				putState(t, data, "probation.json", tc.probation)
			}
			ended, err := EndProbation(data, tc.version)
			if ended != tc.ended || err != nil {
				t.Fatal(ended, err)
			}
			if exists(t, statePath(data, "probation.swap")) {
				t.Fatal("probation.swap must go")
			}
			if exists(t, statePath(data, "probation.json")) != tc.keepProbation {
				t.Fatal("probation.json: want kept", tc.keepProbation)
			}
		})
	}
}

func TestEndProbationRemovesABadFile(t *testing.T) {
	data := t.TempDir()
	putState(t, data, "probation.json", "not json")
	putState(t, data, "probation.count", "1\n")
	if ended, err := EndProbation(data, "0.27.0"); ended || err == nil {
		t.Fatal("a bad file must give an error:", ended, err)
	}
	if exists(t, statePath(data, "probation.json")) || exists(t, statePath(data, "probation.count")) {
		t.Fatal("a bad file must go, so the guard does not roll back a good release")
	}
}

func TestTakeRolledBack(t *testing.T) {
	data := t.TempDir()
	if _, ok, err := TakeRolledBack(data); ok || err != nil {
		t.Fatal("no file:", ok, err)
	}
	putState(t, data, "rolled-back.json", `{"from":"0.26.1","to":"0.27.0","at":5}`)
	p, ok, err := TakeRolledBack(data)
	if !ok || err != nil || p != (Probation{From: "0.26.1", To: "0.27.0", At: 5}) {
		t.Fatal(p, ok, err)
	}
	if exists(t, statePath(data, "rolled-back.json")) {
		t.Fatal("the read must remove the file")
	}
	putState(t, data, "rolled-back.json", `{"from":"0.26.1","to":"0.27.0; rm -rf ~","at":5}`)
	if _, ok, err := TakeRolledBack(data); ok || err != nil {
		t.Fatal("a bad version:", ok, err)
	}
	if exists(t, statePath(data, "rolled-back.json")) {
		t.Fatal("a file with a bad version must go too")
	}
	putState(t, data, "rolled-back.json", "not json")
	if _, ok, err := TakeRolledBack(data); ok || err == nil {
		t.Fatal("bad JSON:", ok, err)
	}
	if exists(t, statePath(data, "rolled-back.json")) {
		t.Fatal("a file that does not parse must go too")
	}
}

func TestSkippedList(t *testing.T) {
	data := t.TempDir()
	if got, err := ReadSkipped(data); got != nil || err != nil {
		t.Fatal(got, err)
	}
	for _, v := range []string{"0.27.0", "v0.27.0", "0.28.0-rc.1"} {
		if err := AddSkipped(data, v); err != nil {
			t.Fatal(v, err)
		}
	}
	if got, err := ReadSkipped(data); err != nil || !slices.Equal(got, []string{"0.27.0", "0.28.0-rc.1"}) {
		t.Fatalf("%q %v: a version that matches a listed one is not added again", got, err)
	}
	if fi, err := os.Stat(statePath(data, "skipped.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v, %v", fi.Mode(), err)
	}
	if err := AddSkipped(data, "latest"); err == nil {
		t.Fatal("a bad version must give an error")
	}
	if err := RemoveSkipped(data, "v0.27.0"); err != nil {
		t.Fatal(err)
	}
	if got, _ := ReadSkipped(data); !slices.Equal(got, []string{"0.28.0-rc.1"}) {
		t.Fatalf("%q", got)
	}
	if err := RemoveSkipped(data, "0.28.0-rc.1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := ReadSkipped(data); got != nil || exists(t, statePath(data, "skipped.json")) {
		t.Fatalf("an empty list removes the file: %q", got)
	}
	if err := RemoveSkipped(t.TempDir(), "0.27.0"); err != nil {
		t.Fatal("no file:", err)
	}
	putState(t, data, "skipped.json", "not json")
	if _, err := ReadSkipped(data); err == nil {
		t.Fatal("a file that does not parse must give an error")
	}
}

func TestWriteStateKeepsRules(t *testing.T) {
	data := t.TempDir()
	os.MkdirAll(StateDir(data), 0o755)
	if err := writeState(data, "x.json", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	dir, _ := os.Stat(StateDir(data))
	file, _ := os.Stat(filepath.Join(StateDir(data), "x.json"))
	left, _ := filepath.Glob(filepath.Join(StateDir(data), "x.json.*.tmp"))
	if dir.Mode().Perm() != 0o700 || file.Mode().Perm() != 0o600 || len(left) != 0 {
		t.Fatal(dir.Mode(), file.Mode(), left)
	}
}
