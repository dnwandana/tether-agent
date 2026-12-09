package security

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestProtectedPathsRefused(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, ".tether")
	p := ProtectedPaths(data, home)
	for _, f := range []string{
		filepath.Join(home, ".ssh/authorized_keys"),
		filepath.Join(home, ".ssh"),
		filepath.Join(data, ".env"),
		filepath.Join(data, "config.yaml"),
		filepath.Join(data, "state.db"),
		filepath.Join(data, "state.db-wal"),
		filepath.Join(data, "state.db-shm"),
		filepath.Join(data, "skills/x/SKILL.md"),
		filepath.Join(data, "scripts"),
		filepath.Join(data, "scripts/a.sh"),
		filepath.Join(data, "memory/memory.md"),
		filepath.Join(data, "memory/user_profile.md"),
		filepath.Join(data, "memory/rules.md"),
	} {
		err := CheckWritable(f, p, false)
		if err == nil {
			t.Fatalf("%s must be refused", f)
		}
		want := "refused: " + f + " is a protected path (see SECURITY.md)"
		if err.Error() != want {
			t.Fatalf("got %q, want %q", err, want)
		}
	}
	if err := CheckWritable(filepath.Join(data, "skills/x/SKILL.md"), p, true); err != nil {
		t.Fatalf("skill_manage may write skills/: %v", err)
	}
	if err := CheckWritable(filepath.Join(data, ".env"), p, true); err == nil {
		t.Fatal("allowSkills must not open .env")
	}
	if err := CheckWritable(filepath.Join(data, "scripts/a.sh"), p, true); err == nil {
		t.Fatal("allowSkills must not open scripts/")
	}
	for _, f := range []string{
		filepath.Join(data, "scripts-old/a.sh"),
		filepath.Join(data, "memory/notes/x.md"),
		filepath.Join(data, "memory.md"),
		filepath.Join(data, "skills-old/x"),
		filepath.Join(home, ".sshx"),
		filepath.Join(data, "config.yaml.bak"),
	} {
		if err := CheckWritable(f, p, false); err != nil {
			t.Fatalf("%s must be writable: %v", f, err)
		}
	}
}

func TestProtectedPathsSkipsEmptyRoots(t *testing.T) {
	if got := ProtectedPaths("", ""); len(got) != 0 {
		t.Fatalf("got %v, want no paths", got)
	}
	if got := ProtectedPaths("", "/home/d"); len(got) != 1+len(homeStartupFiles)+len(homeStartupDirs) || got[0] != "/home/d/.ssh/" {
		t.Fatalf("got %v", got)
	}
}

func TestStartupFilesProtected(t *testing.T) {
	home := t.TempDir()
	p := ProtectedPaths(filepath.Join(home, ".tether"), home)
	for _, rel := range []string{".bashrc", ".zshrc", ".profile", ".netrc", ".gitconfig",
		".config/systemd/user/evil.service", ".config/autostart/evil.desktop", "Library/LaunchAgents/x.plist"} {
		if err := CheckWritable(filepath.Join(home, rel), p, false); !errors.Is(err, ErrProtected) {
			t.Errorf("%s: %v", rel, err)
		}
	}
	for _, rel := range []string{"project/.bashrc.md", ".config/other/x", "notes.txt"} {
		if err := CheckWritable(filepath.Join(home, rel), p, false); err != nil {
			t.Errorf("%s: %v", rel, err)
		}
	}
}

func TestDotDotEscapeRefused(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, ".tether")
	p := ProtectedPaths(data, home)
	f := filepath.Join(data, "scripts", "..", ".env")
	if err := CheckWritable(f, p, false); err == nil {
		t.Fatal("a path with .. into .env must be refused")
	}
}

func TestSymlinkEscapeRefused(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, ".tether")
	ssh := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(ssh, 0o700); err != nil {
		t.Fatal(err)
	}
	p := ProtectedPaths(data, home)
	other := t.TempDir()

	// A folder link: other/link -> ~/.ssh; a new file in it is refused.
	dirLink := filepath.Join(other, "link")
	if err := os.Symlink(ssh, dirLink); err != nil {
		t.Fatal(err)
	}
	if err := CheckWritable(filepath.Join(dirLink, "authorized_keys"), p, false); err == nil {
		t.Fatal("a write through a folder link into ~/.ssh must be refused")
	}

	// A file link: other/keys -> ~/.ssh/authorized_keys (the target exists).
	keys := filepath.Join(ssh, "authorized_keys")
	if err := os.WriteFile(keys, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fileLink := filepath.Join(other, "keys")
	if err := os.Symlink(keys, fileLink); err != nil {
		t.Fatal(err)
	}
	if err := CheckWritable(fileLink, p, false); err == nil {
		t.Fatal("a write through a file link to ~/.ssh must be refused")
	}

	// A dangling file link: other/dangling -> ~/.ssh/new (no target yet).
	dangling := filepath.Join(other, "dangling")
	if err := os.Symlink(filepath.Join(ssh, "new"), dangling); err != nil {
		t.Fatal(err)
	}
	if err := CheckWritable(dangling, p, false); err == nil {
		t.Fatal("a write through a dangling link into ~/.ssh must be refused")
	}

	// A normal file in another folder is writable.
	if err := CheckWritable(filepath.Join(other, "ok.txt"), p, false); err != nil {
		t.Fatal(err)
	}
}

func TestProtectedHomeIsLink(t *testing.T) {
	// The configured home is a link to the real folder; a write by the
	// real path must still be refused.
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	p := ProtectedPaths(filepath.Join(link, ".tether"), link)
	if err := os.MkdirAll(filepath.Join(real, ".tether"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckWritable(filepath.Join(real, ".tether", ".env"), p, false); err == nil {
		t.Fatal("the real path of a protected file must be refused")
	}
}

func TestShellWriteToProtectedIsDangerous(t *testing.T) {
	t.Cleanup(ResetPolicy)
	UpdatePolicy(func(p *Policy) { p.ProtectedPaths = ProtectedPaths("/home/d/.tether", "/home/d") })
	for _, c := range []string{
		"echo x >> /home/d/.ssh/authorized_keys",
		"tee /home/d/.tether/config.yaml < x",
		"cp /tmp/a /home/d/.tether/state.db-wal",
		"sed -i s/a/b/ /home/d/.tether/skills/x/SKILL.md",
		"truncate -s 0 /home/d/.tether/state.db",
		"cat x > /home/d/.tether/scripts/x.sh",
		"cp /tmp/x.sh /home/d/.tether/scripts/",
		"echo x >> /home/d/.tether/memory/memory.md",
		"cp /tmp/p /home/d/.tether/memory/user_profile.md",
		"tee /home/d/.tether/memory/rules.md < x",
		"cp /tmp/x.db /home/d/.tether/snapshots/weekly-20261202.db",
		"echo x > /home/d/.tether/checkpoints/store/HEAD",
		"tee /home/d/.tether/update/skipped.json < x",
	} {
		if _, ok := MatchDangerous(NormalizeCommand(c)); !ok {
			t.Errorf("%q must be dangerous", c)
		}
	}
	if p, ok := MatchDangerous("echo x > /home/d/.tether/notes.txt"); ok {
		t.Fatalf("a write to a normal file matched %s", p.ID)
	}
}

func TestCheckWritableErrorNamesSecurityDoc(t *testing.T) {
	err := CheckWritable("/home/d/.ssh/id_rsa", []string{"/home/d/.ssh/"}, false)
	if err == nil || !strings.Contains(err.Error(), "protected path (see SECURITY.md)") {
		t.Fatal(err)
	}
}

func TestProtectedPathsBackupsAndDBLock(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, ".tether")
	p := ProtectedPaths(data, home)
	for _, f := range []string{
		filepath.Join(data, "backups"),
		filepath.Join(data, "backups/tether-backup-20261028-174210.tar.gz"),
		filepath.Join(data, "state.db.lock"),
		filepath.Join(data, ".env.lock"),
	} {
		if err := CheckWritable(f, p, true); !errors.Is(err, ErrProtected) {
			t.Fatalf("%s: %v", f, err)
		}
	}
	for _, f := range []string{
		filepath.Join(data, "pre-restore-20261029-091500/state.db"),
		filepath.Join(data, "backups-old/x"),
	} {
		if err := CheckWritable(f, p, false); err != nil {
			t.Fatalf("%s must be writable: %v", f, err)
		}
	}
}

// TestProtectedPathsDataFolders checks the folders of the state.db copies, the checkpoint
// store, and the update state. skill_manage (allowSkills) cannot write them either.
func TestProtectedPathsDataFolders(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, ".tether")
	p := ProtectedPaths(data, home)
	for _, f := range []string{
		filepath.Join(data, "snapshots"),
		filepath.Join(data, "snapshots/pre-016-20261202-090000.db"),
		filepath.Join(data, "snapshots/weekly-20261202.db"),
		filepath.Join(data, "checkpoints"),
		filepath.Join(data, "checkpoints/store/HEAD"),
		filepath.Join(data, "checkpoints/meta/0123456789abcdef0123456789abcdef01234567.json"),
		filepath.Join(data, "update"),
		filepath.Join(data, "update/probation.json"),
		filepath.Join(data, "update/skipped.json"),
	} {
		for _, allowSkills := range []bool{false, true} {
			if err := CheckWritable(f, p, allowSkills); !errors.Is(err, ErrProtected) {
				t.Fatalf("%s (allowSkills %v): %v", f, allowSkills, err)
			}
		}
	}
	for _, f := range []string{
		filepath.Join(data, "snapshots-old/x.db"),
		filepath.Join(data, "checkpoints.txt"),
		filepath.Join(data, "update-notes.md"),
		filepath.Join(home, "work/app/checkpoints/x.go"),
	} {
		if err := CheckWritable(f, p, false); err != nil {
			t.Fatalf("%s must be writable: %v", f, err)
		}
	}
}

func TestProtectedPathsIgnoreCase(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, ".tether")
	p := ProtectedPaths(data, home)
	for _, f := range []string{
		filepath.Join(home, ".ZSHRC"),
		filepath.Join(home, ".SSH", "authorized_keys"),
		filepath.Join(data, "SCRIPTS", "x.sh"),
		filepath.Join(data, "state.db-WAL"),
		// U+017F (long s) folds to "s", like on APFS.
		filepath.Join(home, ".\u017fsh", "authorized_keys"),
	} {
		if err := CheckWritable(f, p, false); !errors.Is(err, ErrProtected) {
			t.Errorf("%s must be refused: %v", f, err)
		}
	}
	// The folded prefix ".ssh" is not a folder of ".sshx", so the path stays writable.
	for _, f := range []string{
		filepath.Join(home, ".sshx", "key"),
		filepath.Join(home, ".SSHX", "key"),
	} {
		if err := CheckWritable(f, p, false); err != nil {
			t.Errorf("%s must be writable: %v", f, err)
		}
	}
}

func TestProtectedPathsNFDHome(t *testing.T) {
	parent := t.TempDir()
	nfc := filepath.Join(parent, "Jos\u00e9")  // é as one rune (NFC)
	nfd := filepath.Join(parent, "Jose\u0301") // e and a combining acute accent (NFD)
	p := ProtectedPaths(filepath.Join(nfc, ".tether"), nfc)
	for _, f := range []string{
		filepath.Join(nfd, ".ssh", "authorized_keys"),
		filepath.Join(nfd, ".tether", ".env"),
		filepath.Join(nfd, ".tether", "scripts", "x.sh"),
	} {
		if err := CheckWritable(f, p, false); !errors.Is(err, ErrProtected) {
			t.Errorf("%s must be refused: %v", f, err)
		}
	}
	// The other direction: an NFD home in the list and an NFC path.
	p = ProtectedPaths(filepath.Join(nfd, ".tether"), nfd)
	if err := CheckWritable(filepath.Join(nfc, ".ssh", "authorized_keys"), p, false); !errors.Is(err, ErrProtected) {
		t.Errorf("an NFC path into an NFD home must be refused: %v", err)
	}
}

func TestNewHomePathsProtected(t *testing.T) {
	home := t.TempDir()
	p := ProtectedPaths(filepath.Join(home, ".tether"), home)
	for _, rel := range []string{
		".bash_aliases", ".xinitrc", ".xprofile", ".vimrc",
		".aws/config", ".aws/credentials", ".gnupg/x", ".kube/config", ".docker/config.json",
		".azure/x", ".config/gh/hosts.yml", ".config/gcloud/x",
		".AWS/config", ".Config/GH/hosts.yml",
	} {
		if err := CheckWritable(filepath.Join(home, rel), p, false); !errors.Is(err, ErrProtected) {
			t.Errorf("%s must be refused: %v", rel, err)
		}
	}
	// A folded prefix of a protected folder is not the folder.
	for _, rel := range []string{".local/bin/x", ".AWSome/x", ".config/ghx/x", ".dockerignore"} {
		if err := CheckWritable(filepath.Join(home, rel), p, false); err != nil {
			t.Errorf("%s must be writable: %v", rel, err)
		}
	}
	repo := t.TempDir()
	if err := CheckWritable(filepath.Join(repo, ".git", "hooks", "pre-commit"), p, false); err != nil {
		t.Errorf("a git hook must be writable: %v", err)
	}
}

func TestRealPathDanglingLeaf(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "missing.txt")
	if err := os.Symlink(target, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, filepath.Join(dir, "dirlink")); err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		filepath.Join(dir, "link"):               target,                          // a dangling leaf
		filepath.Join(dir, "dirlink", "new.txt"): filepath.Join(out, "new.txt"),   // a link in the prefix
		filepath.Join(dir, "none", "x"):          filepath.Join(dir, "none", "x"), // no part exists
	} {
		if got := RealPath(in); got != want {
			t.Errorf("RealPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestDotDotAfterLinkRefused checks that ".." applies to the target of the link before it,
// as the kernel does, and not to the text of the path.
func TestDotDotAfterLinkRefused(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, work := filepath.Join(dir, "data"), filepath.Join(dir, "work")
	for _, d := range []string{filepath.Join(data, "sub"), work} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(data, "config.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(data, "sub"), filepath.Join(work, "l")); err != nil {
		t.Fatal(err)
	}
	raw := work + "/l/../config.yaml"
	if got, want := RealPath(raw), filepath.Join(data, "config.yaml"); got != want {
		t.Errorf("RealPath(%q) = %q, want %q", raw, got, want)
	}
	if got, want := RealPath(work+"/l/../new.txt"), filepath.Join(data, "new.txt"); got != want {
		t.Errorf("RealPath of a new file = %q, want %q", got, want)
	}
	if err := CheckWritable(raw, []string{filepath.Join(data, "config.yaml")}, false); !errors.Is(err, ErrProtected) {
		t.Errorf("CheckWritable(%q) = %v, want ErrProtected", raw, err)
	}
	t.Chdir(work)
	if err := CheckWritable("l/../config.yaml", []string{filepath.Join(data, "config.yaml")}, false); !errors.Is(err, ErrProtected) {
		t.Errorf("a relative path: %v, want ErrProtected", err)
	}
}

// protectedHome returns a new home, its data dir, and the resolved entries of the real
// protected paths. The data dir does not exist on the disk.
func protectedHome(t *testing.T) (home, data string, entries []ProtectedEntry) {
	t.Helper()
	home = t.TempDir()
	data = filepath.Join(home, ".tether")
	return home, data, ResolveProtected(ProtectedPaths(data, home))
}

func TestResolveProtected(t *testing.T) {
	home, data, entries := protectedHome(t)
	paths := ProtectedPaths(data, home)
	if got := ResolveProtected(append([]string{""}, paths...)); len(got) != len(paths) {
		t.Fatalf("got %d entries, want %d: an empty path gives no entry", len(got), len(paths))
	}
	byPath := map[string]ProtectedEntry{}
	for _, e := range entries {
		byPath[e.Path] = e
	}
	env := byPath[filepath.Join(data, ".env")]
	if env.Dir || len(env.Bases) == 0 || env.Bases[0] != filepath.Join(data, ".env") {
		t.Fatalf("%+v", env)
	}
	skills := byPath[filepath.Join(data, "skills")+"/"]
	if !skills.Dir || len(skills.Bases) == 0 || skills.Bases[0] != filepath.Join(data, "skills") {
		t.Fatalf("%+v", skills)
	}
}

// A home folder that is a link gives the entry a second base: the real path.
func TestResolveProtectedLinkedHome(t *testing.T) {
	root := t.TempDir()
	realHome := filepath.Join(root, "real")
	if err := os.MkdirAll(filepath.Join(realHome, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "home")
	if err := os.Symlink(realHome, link); err != nil {
		t.Fatal(err)
	}
	entries := ResolveProtected([]string{filepath.Join(link, ".ssh") + "/"})
	if len(entries) != 1 || len(entries[0].Bases) != 2 || entries[0].Bases[0] != filepath.Join(link, ".ssh") {
		t.Fatalf("%+v", entries)
	}
	e, ok := MatchProtected(filepath.Join(realHome, ".ssh", "id_ed25519"), entries)
	if !ok || e.Path != filepath.Join(link, ".ssh")+"/" {
		t.Fatalf("%+v %v", e, ok)
	}
}

// No protected path exists on the disk. MatchProtected still matches the clean form of
// each path, and it returns the entry of the policy.
func TestMatchProtectedMissingPath(t *testing.T) {
	home, data, entries := protectedHome(t)
	for path, want := range map[string]string{
		filepath.Join(data, ".env"):                         filepath.Join(data, ".env"),
		filepath.Join(data, "state.db-wal"):                 filepath.Join(data, "state.db"),
		filepath.Join(data, "skills", "x", "SKILL.md"):      filepath.Join(data, "skills") + "/",
		filepath.Join(data, "skills"):                       filepath.Join(data, "skills") + "/",
		data + "/memory/../.env":                            filepath.Join(data, ".env"),
		filepath.Join(home, ".ssh", "authorized_keys"):      filepath.Join(home, ".ssh") + "/",
		filepath.Join(data, "cache", "mcp-tools", "a.json"): filepath.Join(data, "cache", "mcp-tools") + "/",
	} {
		e, ok := MatchProtected(path, entries)
		if !ok || e.Path != want {
			t.Errorf("%s: got %q, %v; want %q", path, e.Path, ok, want)
		}
	}
	for _, path := range []string{
		home,
		data,
		filepath.Join(data, "memory"),
		filepath.Join(data, "config.yaml.bak"),
		filepath.Join(data, "skills-old", "x"),
		filepath.Join(data, "cache", "rs-1", "script.py"),
	} {
		if e, ok := MatchProtected(path, entries); ok {
			t.Errorf("%s matched %q", path, e.Path)
		}
	}
}

// MatchProtected gives the same answer as CheckWritable, also for a link and for a
// different case.
func TestMatchProtectedSameAsCheckWritable(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, ".tether")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, ".env"), []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "l")
	if err := os.Symlink(data, link); err != nil {
		t.Fatal(err)
	}
	protected := ProtectedPaths(data, home)
	entries := ResolveProtected(protected)
	for _, path := range []string{
		filepath.Join(data, ".env"),
		filepath.Join(data, ".ENV"),
		filepath.Join(link, ".env"),
		filepath.Join(link, "config.yaml"),
		link + "/memory/../.env",
		filepath.Join(home, ".SSH", "id"),
		filepath.Join(home, "notes.txt"),
		filepath.Join(link, "notes.txt"),
		filepath.Join(data, "cache", "rs-1", "x.py"),
	} {
		_, got := MatchProtected(path, entries)
		want := CheckWritable(path, protected, false) != nil
		if got != want {
			t.Errorf("%s: MatchProtected gave %v, CheckWritable gave %v", path, got, want)
		}
	}
}

func TestProtectedPathsMCPCache(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, ".tether")
	p := ProtectedPaths(data, home)
	if !slices.Contains(p, filepath.Join(data, "cache", "mcp-tools")+"/") {
		t.Fatalf("the MCP tool cache is not a protected path: %v", p)
	}
	for _, f := range []string{
		filepath.Join(data, "cache", "mcp-tools"),
		filepath.Join(data, "cache", "mcp-tools", "github.json"),
	} {
		for _, allowSkills := range []bool{false, true} {
			if err := CheckWritable(f, p, allowSkills); !errors.Is(err, ErrProtected) {
				t.Fatalf("%s (allowSkills %v): %v", f, allowSkills, err)
			}
		}
	}
	for _, f := range []string{
		filepath.Join(data, "cache", "rs-1", "script.py"),
		filepath.Join(data, "cache", "mcp-tools-old", "x.json"),
		filepath.Join(data, "cache", "x.json"),
	} {
		if err := CheckWritable(f, p, false); err != nil {
			t.Fatalf("%s must be writable: %v", f, err)
		}
	}
}
