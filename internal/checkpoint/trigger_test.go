package checkpoint

import (
	"encoding/json"
	"reflect"
	"testing"
)

// TestDestructivePatterns checks the Hermes command patterns and the overwrite rule. The
// overwrite rule does not match N>&M or >/dev/null.
func TestDestructivePatterns(t *testing.T) {
	for cmd, want := range map[string]bool{
		"rm -f a.txt":                       true,
		"rmdir old":                         true,
		"cp a b":                            true,
		"install -m 644 a /usr/x":           true,
		"mv a b":                            true,
		"sed -i 's/a/b/' main.go":           true,
		"truncate -s 0 app.log":             true,
		"dd if=/dev/zero of=x bs=1 count=1": true,
		"shred -u key.txt":                  true,
		"git reset --hard HEAD":             true,
		"git clean -fd":                     true,
		"git checkout -- main.go":           true,
		"make && rm -rf dist":               true,
		"x=1; mv a b":                       true,
		"false || cp a b":                   true,
		"echo hi > out.txt":                 true,
		"echo hi >out.txt":                  true,
		"cat a >| b":                        true,
		"ls -la":                            false,
		"sed 's/a/b/' main.go":              false,
		"git status":                        false,
		"git checkoutx":                     false,
		"grep -rn form .":                   false,
		"echo hi >> out.txt":                false,
		"go test ./... 2>&1":                false,
		"make >/dev/null 2>&1":              false,
		"make > /dev/null":                  false,
		"make &>/dev/null":                  false,
		"echo hi >&2":                       false,
		"cat a | tee b":                     false,
	} {
		if got := destructive(cmd); got != want {
			t.Errorf("destructive(%q) = %v, want %v", cmd, got, want)
		}
	}
}

func TestTargetsFileTools(t *testing.T) {
	t.Setenv("HOME", "/h")
	for _, c := range []struct {
		tool, args, workDir, path string
		want                      []string
	}{
		{"write_file", `{"path":"x"}`, "/w", "/w/sub/f.txt", []string{"/w/sub"}},
		{"write_file", `{"path":"/p/src/a.go"}`, "/w", "/p/src/a.go", []string{"/p/src"}},
		{"patch", `{"path":"x"}`, "", "/proc-cwd/f.go", []string{"/proc-cwd"}},
		{"patch", `{"path":"x"}`, "/w", "/p/../q/x.go", []string{"/q"}},
		{"write_file", `{"path":"x"}`, "/w", "", nil},
		{"read_file", `{"path":"/p/a.go"}`, "/w", "/p/a.go", nil},
		{"acp_delegate", `{"task":"x"}`, "/w", "", nil},
	} {
		var paths []string
		if c.path != "" {
			paths = []string{c.path}
		}
		got := Targets(c.tool, json.RawMessage(c.args), c.workDir, paths)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("Targets(%s, %s, %q, %v) = %v, want %v", c.tool, c.args, c.workDir, paths, got, c.want)
		}
	}
}

func TestTargetsTerminal(t *testing.T) {
	t.Setenv("HOME", "/h")
	for _, c := range []struct {
		args, workDir string
		want          []string
	}{
		{`{"command":"ls -la"}`, "/h", nil},
		{`{"command":"rm a.txt","background":true}`, "/h", []string{"/h"}},
		{`{"command":"cd /p/app && rm -rf dist","background":true}`, "/h", []string{"/p/app"}},
		{`{"command":"ls -la","background":true}`, "/h", nil},
		{`{"command":"rm a.txt"}`, "/h", []string{"/h"}},
		{`{"command":"rm a.txt"}`, "", nil},
		{`{"command":"rm a.txt","workdir":"/p/app"}`, "/h", []string{"/p/app"}},
		{`{"command":"rm a.txt","workdir":"sub"}`, "/h", []string{"/h/sub"}},
		{`{"command":"cd /p/app && rm -rf dist"}`, "/h", []string{"/p/app"}},
		{`{"command":"cd ~/app; sed -i s/a/b/ main.go"}`, "/w", []string{"/h/app"}},
		{`{"command":"cd \"/p/my app\" && rm x"}`, "/h", []string{"/p/my app"}},
		{`{"command":"cd src && rm x","workdir":"/p/app"}`, "/h", []string{"/p/app/src"}},
		{`{"command":"sed -i s/a/b/ /p/app/main.go"}`, "/h", []string{"/h", "/p/app"}},
		{`{"command":"cd /p/app && cp /q/x.txt /r/out/"}`, "/h", []string{"/p/app", "/q", "/r/out"}},
		{`{"command":"cd /p/app && rm a.txt > /dev/null 2>&1"}`, "/h", []string{"/p/app"}},
		{`{"command":"cd /p/app && echo x > /p/app/b/c.txt"}`, "/h", []string{"/p/app", "/p/app/b"}},
		{`{"command":"cd $PROJ && rm x"}`, "/h", nil},
		{`{"command":"cd /p || exit; rm x"}`, "/h", []string{"/p"}},
		{`{"command":"cd /p && make && cd /q && rm x"}`, "/h", []string{"/p", "/q"}},
		{`{"command":"cd /p && cd sub && rm x"}`, "/h", []string{"/p/sub"}},
		{`{"command":"cd x | true && rm a"}`, "/h", []string{"/h"}},
		{`{"command":"ls | xargs rm -f"}`, "/h", []string{"/h"}},
		{`{"command":"find . -exec rm {} \\;"}`, "/h", []string{"/h"}},
		{`{"command":"sudo rm /etc/x.conf"}`, "/h", []string{"/h", "/etc"}},
		{`{"command":"timeout 10 mv a b"}`, "/h", []string{"/h"}},
		{`{"command":"env X=1 rm a"}`, "/h", []string{"/h"}},
		{`{"command":"cd && rm x"}`, "/h", nil},
		// The parser cannot read these commands. They still take a checkpoint, and a leading
		// cd still moves the base folder.
		{`{"command":"$RM /tmp/x; rm a"}`, "/h", []string{"/h", "/tmp"}},
		{`{"command":"$RM /tmp/x; rm /q/b >/r/c.txt"}`, "/h", []string{"/h", "/tmp", "/q", "/r"}},
		{`{"command":"cd /p && $RM x; rm y"}`, "/h", []string{"/p"}},
		{`{"command":"cd /p; $RM x; rm /q/y"}`, "/h", []string{"/p", "/q"}},
		// A popd with an empty stack keeps the folder. A popd goes back to the folder of
		// its pushd. A popd with an argument makes the folder unknown.
		{`{"command":"rm a && popd"}`, "/h", []string{"/h"}},
		{`{"command":"rm a; popd; rm /q/b"}`, "/h", []string{"/h", "/q"}},
		{`{"command":"pushd /p; rm a; popd; rm b"}`, "/h", []string{"/p", "/h"}},
		{`{"command":"pushd /p; popd +1; rm b /q/c"}`, "/h", []string{"/q"}},
		{`{"command":"pushd /p && rm a && popd"}`, "/h", []string{"/p"}},
		{`{"command":"popd; rm a"}`, "/h", []string{"/h"}},
		{`{"command":"cd /p && popd && rm a"}`, "/h", []string{"/p"}},
		{`{"command":"echo hi 2>&1 >/dev/null"}`, "/h", nil},
		{`{bad`, "/h", nil},
	} {
		got := Targets("terminal", json.RawMessage(c.args), c.workDir, nil)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("Targets(terminal, %s, %q) = %v, want %v", c.args, c.workDir, got, c.want)
		}
	}
}

func TestAbsFromHome(t *testing.T) {
	t.Setenv("HOME", "/h")
	for _, c := range []struct{ base, p, want string }{
		{"/w", "~", "/h"},
		{"/w", "~/a", "/h/a"},
		{"/w", "~x", "/w/~x"},
		{"/w", "a", "/w/a"},
		{"", "a", ""},
		{"/w", "/abs/../x", "/x"},
	} {
		if got := absFrom(c.base, c.p); got != c.want {
			t.Errorf("absFrom(%q, %q) = %q, want %q", c.base, c.p, got, c.want)
		}
	}
	t.Setenv("HOME", "")
	if got := absFrom("/w", "~/a"); got != "" {
		t.Errorf("absFrom with no HOME = %q, want \"\"", got)
	}
}

// TestDestructiveParsedCommands checks the second arm of the trigger: the verbs on each
// parsed command, the verbs that the regex does not have, and a command that the reader
// cannot read.
func TestDestructiveParsedCommands(t *testing.T) {
	for cmd, want := range map[string]bool{
		// The regex on the raw text misses these 28 forms.
		"bash -c 'rm -rf build'":             true,
		`sh -c "mv a b"`:                     true,
		"echo $(rm -rf build)":               true,
		"(rm -rf build)":                     true,
		"true|rm a":                          true,
		"cat list.txt | xargs -n1 shred":     true,
		"timeout 30 bash -c 'git clean -fd'": true,
		"find . -name '*.tmp' -delete":       true,
		"git switch -f main":                 true,
		"git restore .":                      true,
		"git -C /p/app switch -f main":       true,
		"git --work-tree /p reset --hard":    true,
		"git --git-dir /p/.git clean -fd":    true,
		"sed -ni 's/a/b/' main.go":           true,
		"sed --in-place 's/a/b/' main.go":    true,
		"git stash":                          true,
		"git stash -u":                       true,
		"git stash -m wip":                   true,
		"git stash -m list":                  true,
		"git apply --stat --apply fix.diff":  true,
		"git stash push -m wip":              true,
		"git stash pop":                      true,
		"git stash drop":                     true,
		"git apply fix.diff":                 true,
		"git -C /p/app apply fix.diff":       true,
		"git am 0001-fix.patch":              true,
		"patch -p1 -i fix.diff":              true,
		"/usr/bin/patch -p1 -i fix.diff":     true,
		// A program path and a wrapper.
		"/bin/rm -f a.txt":            true,
		"env X=1 /usr/bin/mv a b":     true,
		"sudo timeout 10 rm -rf dist": true,
		// The first arm stays: the reader does not open these forms.
		"echo rm -rf x":                 true,
		"find . -exec rm {} +":          true,
		"bash <<EOF\nrm -rf build\nEOF": true,
		// A command that the reader cannot read takes a checkpoint.
		`echo "unterminated`: true,
		"$RM x":              true,
		// No verb.
		"cat a | tee b":                   false,
		"bash -c 'ls'":                    false,
		"find . -name x":                  false,
		"git log --grep switch":           false,
		"git -c core.x=1 status":          false,
		"git stash list":                  false,
		"git stash show -p":               false,
		"git apply --check fix.diff":      false,
		"git apply --stat fix.diff":       false,
		"git apply --numstat fix.diff":    false,
		"patch --dry-run -p1 -i fix.diff": false,
		"git --work-tree=/p status":       false,
		"sed -n 's/a/b/p' main.go":        false,
	} {
		if got := destructive(cmd); got != want {
			t.Errorf("destructive(%q) = %v, want %v", cmd, got, want)
		}
	}
}

// TestTargetsOfParsedCommands: a command that only the second arm finds gets its folders.
func TestTargetsOfParsedCommands(t *testing.T) {
	t.Setenv("HOME", "/h")
	for _, c := range []struct {
		args, workDir string
		want          []string
	}{
		{`{"command":"bash -c 'rm -rf build'"}`, "/h", []string{"/h"}},
		{`{"command":"cd /p/app && git switch -f main"}`, "/h", []string{"/p/app"}},
		{`{"command":"cd /p/app && git apply fix.diff"}`, "/h", []string{"/p/app"}},
		{`{"command":"find /p/app/tmp -name x -delete"}`, "/h", []string{"/h", "/p/app"}},
		{`{"command":"$RM x"}`, "/h", []string{"/h"}},
		{`{"command":"bash -c 'rm -rf build'","background":true}`, "/h", []string{"/h"}},
		{`{"command":"bash -c 'ls'"}`, "/h", nil},
	} {
		got := Targets("terminal", json.RawMessage(c.args), c.workDir, nil)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("Targets(terminal, %s, %q) = %v, want %v", c.args, c.workDir, got, c.want)
		}
	}
}
