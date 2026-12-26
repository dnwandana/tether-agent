package security

import (
	"slices"
	"strings"
	"testing"
)

// dirsAfter runs each part of cmd through step and returns the list.
func dirsAfter(cmd, workdir, home string) dirList {
	d := newDirList(workdir)
	p := ReadCommand(cmd)
	for _, c := range p.Cmds {
		d.step(c, p, home)
	}
	return d
}

func TestDirListSteps(t *testing.T) {
	const home = "/home/u"
	for _, c := range []struct {
		cmd, workdir string
		dirs         []string
		unknown      bool
	}{
		{"ls", "/w", []string{"/w"}, false},
		{"ls", "", nil, true},
		// A cd can fail, so the folder before it stays in the list.
		{"cd /x && ls", "/w", []string{"/w", "/x"}, false},
		{"cd /x; ls", "/w", []string{"/w", "/x"}, false},
		{"cd sub; ls", "/w", []string{"/w", "/w/sub"}, false},
		{"cd /x && cd y && ls", "/w", []string{"/w", "/x", "/w/y", "/x/y"}, false},
		{"pushd /x && ls", "/w", []string{"/w", "/x"}, false},
		{"cd && ls", "/w", []string{"/w", "/home/u"}, false},
		{"cd ~ && ls", "/w", []string{"/w", "/home/u"}, false},
		{"cd ~/p && ls", "/w", []string{"/w", "/home/u/p"}, false},
		{"cd $HOME/p && ls", "/w", []string{"/w", "/home/u/p"}, false},
		{"cd ${HOME} && ls", "/w", []string{"/w", "/home/u"}, false},
		{"cd /x && cd /x && ls", "/w", []string{"/w", "/x"}, false},
		// The list is unknown from the start, and a literal folder is still a possible folder.
		{"cd /x && ls", "", []string{"/x"}, true},
		{"cd - && ls", "/w", []string{"/w"}, true},
		{"cd $D && ls", "/w", []string{"/w"}, true},
		{"cd ~bob && ls", "/w", []string{"/w"}, true},
		{"popd; ls", "/w", []string{"/w"}, true},
		{"pushd; ls", "/w", []string{"/w"}, true},
		{"pushd +1; ls", "/w", []string{"/w"}, true},
		{"(cd /x && ls)", "/w", []string{"/w"}, true},
		{"cd /x | ls", "/w", []string{"/w"}, true},
		{"bash -c 'cd /x && ls'", "/w", []string{"/w"}, true},
	} {
		d := dirsAfter(c.cmd, c.workdir, home)
		if !slices.Equal(d.dirs, c.dirs) || d.unknown != c.unknown {
			t.Errorf("%q in %q: got %v, unknown %v; want %v, unknown %v", c.cmd, c.workdir, d.dirs, d.unknown, c.dirs, c.unknown)
		}
	}
	// With no home folder, a cd to the home folder makes the list unknown.
	if d := dirsAfter("cd && ls", "/w", ""); !d.unknown || !slices.Equal(d.dirs, []string{"/w"}) {
		t.Errorf("no home: got %v, unknown %v", d.dirs, d.unknown)
	}
}

// hidden is true only when the main shell went to a folder that the gate cannot name.
func TestDirListHidden(t *testing.T) {
	const home = "/home/u"
	for _, c := range []struct {
		cmd, workdir, home string
		hidden             bool
	}{
		{"cd - && ls", "/w", home, true},
		{"popd; ls", "/w", home, true},
		{"pushd; ls", "/w", home, true},
		{"pushd +1; ls", "/w", home, true},
		{`cd "$X" && ls`, "/w", home, true},
		{`cd "$X" && ls`, "", home, true},
		{"cd `pwd` && ls", "/w", home, true},
		{"cd ~bob && ls", "/w", home, true},
		{"cd ~+ && ls", "/w", home, true},
		{"cd /x/sc* && ls", "/w", home, true},
		{"cd && ls", "/w", "", true},
		{"CDPATH=/x cd scripts && ls", "/w", home, true},
		{"export CDPATH=/x; cd scripts && ls", "/w", home, true},
		// A folder that the gate can name, and a list that is unknown for another reason.
		{"ls", "/w", home, false},
		{"ls", "", home, false},
		{"cd /x && ls", "/w", home, false},
		{"cd /x && ls", "", home, false},
		{"cd sub; ls", "/w", home, false},
		{"cd ~/p && ls", "/w", home, false},
		{"cd $HOME/p && ls", "/w", home, false},
		{"(cd web && npm ci) && rm -rf scripts/tmp", "/w", home, false},
		{`(cd "$X" && ls)`, "/w", home, false},
		{`x=$(cd "$X" && pwd); ls`, "/w", home, false},
		{"cd /x | ls", "/w", home, false},
		{`bash -c 'cd "$X" && ls'`, "/w", home, false},
		{strings.Repeat("cd a; ", 40) + "ls", "/w", home, false},
	} {
		d := dirsAfter(c.cmd, c.workdir, c.home)
		if d.hidden != c.hidden {
			t.Errorf("%q in %q: hidden %v, want %v", c.cmd, c.workdir, d.hidden, c.hidden)
		}
		if d.hidden && !d.unknown {
			t.Errorf("%q in %q: a hidden list must be unknown", c.cmd, c.workdir)
		}
	}
	// A CDPATH assignment does not remove the folder of the word from the list.
	if d := dirsAfter("CDPATH=/x cd scripts && ls", "/w", home); !slices.Equal(d.dirs, []string{"/w", "/w/scripts"}) {
		t.Errorf("CDPATH: got %v", d.dirs)
	}
}

func TestHasExpansion(t *testing.T) {
	const home = "/home/u"
	for _, c := range []struct {
		s, home string
		want    bool
	}{
		{"$D/x", home, true},
		{"`pwd`/x", home, true},
		{"~root/x", home, true},
		{"~+", home, true},
		{"$HOME/$f", home, true},
		{"~/x", "", true},
		{"~/x", home, false},
		{"~", home, false},
		{"$HOME/x", home, false},
		{"${HOME}", home, false},
		{"/tmp/a~b", home, false},
		{"scripts/x", home, false},
		{"", home, false},
	} {
		if got := hasExpansion(c.s, c.home); got != c.want {
			t.Errorf("hasExpansion(%q, %q) = %v, want %v", c.s, c.home, got, c.want)
		}
	}
}

// Each relative cd can double the list, so the list has a limit.
func TestDirListLimit(t *testing.T) {
	d := dirsAfter(strings.Repeat("cd a; ", 40)+"ls", "/w", "/home/u")
	if !d.unknown || len(d.dirs) > maxTargetDirs {
		t.Fatalf("got %d folders, unknown %v; want at most %d folders and unknown", len(d.dirs), d.unknown, maxTargetDirs)
	}
}

func TestDirListForCmd(t *testing.T) {
	d := newDirList("/w")
	for cmd, unknown := range map[string]bool{
		"env -C /x rm .env":            true,
		"env --chdir=/x rm .env":       true,
		"env -C/x rm .env":             true,
		"sudo -D /x rm .env":           true,
		"sudo --chdir /x rm .env":      true,
		"sudo --chdir=/x rm .env":      true,
		"chroot /x rm .env":            true,
		"sudo -R /x rm .env":           true,
		"sudo --chroot=/x rm .env":     true,
		"sudo -i rm .env":              true,
		"su - -c 'rm .env'":            true,
		"su -l -c 'rm .env'":           true,
		"runuser --login -c 'rm .env'": true,
		"unshare -w /x rm .env":        true,
		"unshare --wd /x rm .env":      true,
		"unshare --wd=/x rm .env":      true,
		"unshare -R /x rm .env":        true,
		"unshare --root /x rm .env":    true,
		"unshare --root=/x rm .env":    true,
		"unshare -m rm .env":           false,
		// nsenter -w and -r with no value use the folder of the target process.
		"nsenter -t 1 -w rm .env":            true,
		"nsenter -t 1 -w/x rm .env":          true,
		"nsenter -t 1 --wd rm .env":          true,
		"nsenter -t 1 --wd=/x rm .env":       true,
		"nsenter -t 1 -r rm .env":            true,
		"nsenter -t 1 --root rm .env":        true,
		"nsenter -t 1 --root=/x rm .env":     true,
		"nsenter -t 1 -m rm .env":            false,
		"docker exec -w /x c rm .env":        true,
		"docker exec --workdir=/x c rm .env": true,
		"docker exec c rm .env":              false,
		"env X=1 rm .env":                    false,
		"sudo rm .env":                       false,
		"sudo -u root rm .env":               false,
		"timeout 30 rm .env":                 false,
		// An option of the inner command is not an option of the wrapper.
		"sudo grep -D skip x .env":  false,
		"unshare -m grep -w x .env": false,
	} {
		wrapper := ReadCommand(cmd).Cmds[0]
		got := d.forCmd(wrapper)
		if got.unknown != unknown {
			t.Errorf("%q: unknown %v, want %v", cmd, got.unknown, unknown)
		}
		if got.hidden != unknown {
			t.Errorf("%q: hidden %v, want %v", cmd, got.hidden, unknown)
		}
		if unknown && len(got.dirs) != 0 {
			t.Errorf("%q: the list behind the wrapper must have no folder, got %v", cmd, got.dirs)
		}
		if !unknown && !slices.Equal(got.dirs, d.dirs) {
			t.Errorf("%q: got %v, want %v", cmd, got.dirs, d.dirs)
		}
	}
	if d.unknown || !slices.Equal(d.dirs, []string{"/w"}) {
		t.Fatalf("forCmd changed its receiver: %+v", d)
	}
}

// Each wrapper of the wrapper table with a long option that sets the folder or the root
// folder gives an unknown list behind it.
func TestDirListForCmdWrapperTable(t *testing.T) {
	d := newDirList("/w")
	folderOpts := []string{"chdir", "chroot", "wd", "root", "workdir", "directory"}
	n := 0
	for name, s := range wrapperTable {
		for _, long := range append(strings.Fields(s.lval), strings.Fields(s.lopt)...) {
			if !slices.Contains(folderOpts, long) {
				continue
			}
			cmd := name + " --" + long + "=/x rm .env"
			if s.form == formExec {
				cmd = name + " exec --" + long + "=/x c rm .env"
				if long == "root" {
					cmd = name + " --root=/x exec c rm .env"
				}
			}
			p := ReadCommand(cmd)
			if !p.Read || len(p.Cmds) < 2 {
				t.Errorf("%q: the reader did not find the inner command: %q", cmd, p.Why)
				continue
			}
			if got := d.forCmd(p.Cmds[0]); !got.unknown {
				t.Errorf("%q: the list behind the wrapper must be unknown", cmd)
			}
			n++
		}
	}
	if n < 8 {
		t.Fatalf("tested %d folder options, want at least 8", n)
	}
}

func TestTargetPaths(t *testing.T) {
	const home = "/home/u"
	known := dirList{dirs: []string{"/w", "/x"}}
	partly := dirList{dirs: []string{"/w"}, unknown: true}
	for _, c := range []struct {
		word  string
		d     dirList
		paths []string
		ok    bool
	}{
		{"/a/b", known, []string{"/a/b"}, true},
		// The path is not cleaned: the caller resolves a ".." after a link as the kernel does.
		{"/a/../b", known, []string{"/a/../b"}, true},
		{"~", known, []string{"/home/u"}, true},
		{"~/.bashrc", known, []string{"/home/u/.bashrc"}, true},
		{"$HOME", known, []string{"/home/u"}, true},
		{"$HOME/.ssh/id", known, []string{"/home/u/.ssh/id"}, true},
		{"${HOME}/.ssh", known, []string{"/home/u/.ssh"}, true},
		{".env", known, []string{"/w/.env", "/x/.env"}, true},
		{"sub/../.env", known, []string{"/w/sub/../.env", "/x/sub/../.env"}, true},
		// An unknown list still gives the paths of its known folders.
		{".env", partly, []string{"/w/.env"}, false},
		{".env", dirList{unknown: true}, nil, false},
		{"/a/b", dirList{unknown: true}, []string{"/a/b"}, true},
		{"$D/.env", known, nil, false},
		{"$HOMER/.env", known, nil, false},
		{"`pwd`/.env", known, nil, false},
		{"$(pwd)/.env", known, nil, false},
		{"~bob/.env", known, nil, false},
		// A glob in the last element stays in the path. A glob in a folder part cannot be resolved.
		{"/a/b*", known, []string{"/a/b*"}, true},
		{"*.md", known, []string{"/w/*.md", "/x/*.md"}, true},
		{"/a/*/b", known, nil, false},
		// An option and an empty word are not paths.
		{"-rf", known, nil, true},
		{"--output=/x", known, nil, true},
		{"", known, nil, true},
	} {
		paths, ok := targetPaths(c.word, c.d, home)
		if !slices.Equal(paths, c.paths) || ok != c.ok {
			t.Errorf("targetPaths(%q, %+v) = %v, %v; want %v, %v", c.word, c.d, paths, ok, c.paths, c.ok)
		}
	}
	if paths, ok := targetPaths("~/.bashrc", known, ""); ok || len(paths) != 0 {
		t.Errorf("no home: got %v, %v", paths, ok)
	}
}

func TestTargetWords(t *testing.T) {
	c := SimpleCmd{
		Argv:   []string{"dd", "if=/a", "of=/b", "-o/x", "--output=/y", "-v", "z"},
		Redirs: []string{">", "/r", "2>>", "log"},
	}
	want := []string{"if=/a", "/a", "of=/b", "/b", "-o/x", "/x", "--output=/y", "/y", "-v", "z", "/r", "log"}
	if got := targetWords(c); !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := targetWords(SimpleCmd{Argv: []string{"ls"}}); len(got) != 0 {
		t.Fatalf("got %q, want no words", got)
	}
}

// TestWrapperOptionsTrap: wrapperOptions reads the options of trap with its default arm, so
// the action word is not an option of trap.
func TestWrapperOptionsTrap(t *testing.T) {
	got, pos, ok := wrapperOptions(SimpleCmd{Argv: []string{"trap", "--", "rm -rf x", "EXIT"}})
	if !ok || pos != nil || len(got) != 1 || got[0].name != "--" {
		t.Fatalf("%+v %v %v", got, pos, ok)
	}
	if _, _, ok := wrapperOptions(SimpleCmd{Argv: []string{"trap", "-x", "ls", "EXIT"}}); ok {
		t.Fatal("an option that the table does not know must fail")
	}
}
