package checkpoint

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dnwandana/tether-agent/internal/security"
)

// mkdirs makes each folder under root.
func mkdirs(t *testing.T, root string, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// touch makes each file under root with no content.
func touch(t *testing.T, root string, files ...string) {
	t.Helper()
	for _, f := range files {
		p := filepath.Join(root, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFolderRule(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	data := filepath.Join(home, ".tether")
	tmp := filepath.Join(root, "tmp")
	mkdirs(t, root, "home/work/app/src/pkg", "home/notes", "home/.tether/skills/x", "home/.ssh/keys",
		"home/.config/fish", "home/work/secret/x", "home/work/refd/sub/deep", "home/srv/site", "tmp/job")
	touch(t, root, "home/work/app/go.mod", "home/work/refd/sub/Makefile", "home/srv/site/package.json")
	if err := os.Symlink(filepath.Join(home, "work/app/src"), filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(data, "skills"), filepath.Join(home, "datalink")); err != nil {
		t.Fatal(err)
	}
	protected := append(security.ProtectedPaths(data, home), filepath.Join(home, "work/secret")+"/")
	r := folderRule{Home: home, DataDir: data, TempDir: tmp, Protected: protected}
	refs := map[string]bool{filepath.Join(home, "work/refd"): true}
	hasRef := func(dir string) bool { return refs[dir] }

	for _, c := range []struct {
		name, start, want string
	}{
		{"a marker above the start", "home/work/app/src/pkg", "home/work/app"},
		{"no marker gives the folder itself", "home/notes", "home/notes"},
		{"a missing folder starts at its nearest parent", "home/work/app/new/dir", "home/work/app"},
		{"a symlink resolves to its real folder", "home/link", "home/work/app"},
		{"an existing ref wins over a deeper marker", "home/work/refd/sub/deep", "home/work/refd"},
		{"a project outside the work folder", "home/srv/site", "home/srv/site"},
		{"the home folder", "home", ""},
		{"a folder above the home folder", ".", ""},
		{"the data dir", "home/.tether", ""},
		{"a folder in the data dir", "home/.tether/skills/x", ""},
		{"a symlink into the data dir", "home/datalink", ""},
		{"the temp folder", "tmp", ""},
		{"a folder in the temp folder", "tmp/job", ""},
		{"a protected folder", "home/.ssh/keys", ""},
		{"a folder in a protected path", "home/work/secret/x", ""},
		{"a folder that holds a protected path", "home/.config", ""},
	} {
		got, ok := r.project(filepath.Join(root, c.start), hasRef)
		want := ""
		if c.want != "" {
			want = filepath.Join(root, c.want)
		}
		if got != want || ok != (want != "") {
			t.Errorf("%s: got %q, %v; want %q", c.name, got, ok, want)
		}
	}
	if got, ok := r.project("/", hasRef); ok {
		t.Errorf("/ must be refused, got %q", got)
	}
}

// TestFolderRuleHoldsDataDir refuses a project folder that holds the data dir.
func TestFolderRuleHoldsDataDir(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	mkdirs(t, root, "home/work/app/src", "home/work/app/state", "tmp")
	touch(t, root, "home/work/app/go.mod")
	r := folderRule{Home: home, DataDir: filepath.Join(home, "work/app/state"), TempDir: filepath.Join(root, "tmp")}
	if got, ok := r.project(filepath.Join(home, "work/app/src"), nil); ok {
		t.Fatalf("a project that holds the data dir must be refused, got %q", got)
	}
}

func TestWithin(t *testing.T) {
	for _, c := range []struct {
		path, base string
		want       bool
	}{
		{"/a/b", "/a/b", true},
		{"/a/b/c", "/a/b", true},
		{"/a/bc", "/a/b", false},
		{"/a", "/a/b", false},
		{"/x", "/", true},
	} {
		if got := within(c.path, c.base); got != c.want {
			t.Errorf("within(%q, %q) = %v", c.path, c.base, got)
		}
	}
}
