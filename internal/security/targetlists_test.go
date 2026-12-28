package security

import (
	"path/filepath"
	"testing"
)

// partOf reads cmd and returns its first part whose program has the base name prog.
func partOf(t *testing.T, cmd, prog string) (SimpleCmd, Parsed) {
	t.Helper()
	p := ReadCommand(cmd)
	for _, c := range p.Cmds {
		if len(c.Argv) > 0 && filepath.Base(c.Argv[0]) == prog {
			return c, p
		}
	}
	t.Fatalf("%q has no part with the program %q", cmd, prog)
	return SimpleCmd{}, p
}

func TestReadProgram(t *testing.T) {
	for _, c := range []struct {
		cmd, prog string
		want      bool
	}{
		{"cat /d/.env", "cat", true},
		{"/usr/bin/cat /d/.env", "cat", true},
		{"head -n 3 /d/.env", "head", true},
		{"tail -f /d/x.log", "tail", true},
		{"less /d/x", "less", true},
		{"more /d/x", "more", true},
		{"grep -rn x /d", "grep", true},
		{"egrep x /d/f", "egrep", true},
		{"fgrep x /d/f", "fgrep", true},
		{"ls -la /d", "ls", true},
		{"stat /d/f", "stat", true},
		{"file /d/f", "file", true},
		{"wc -l /d/f", "wc", true},
		{"diff /d/a /d/b", "diff", true},
		{"cmp /d/a /d/b", "cmp", true},
		{"sha256sum /d/f", "sha256sum", true},
		{"sha1sum /d/f", "sha1sum", true},
		{"md5sum /d/f", "md5sum", true},
		{"shasum /d/f", "shasum", true},
		{"md5 /d/f", "md5", true},
		{"du -sh /d", "du", true},
		{"realpath /d/f", "realpath", true},
		{"readlink /d/f", "readlink", true},
		{"basename /d/f", "basename", true},
		{"dirname /d/f", "dirname", true},
		{"test -f /d/f", "test", true},
		{"[ -f /d/f ]", "[", true},
		{"echo /d/f", "echo", true},
		{"printf %s /d/f", "printf", true},
		{"cd /d", "cd", true},
		{"pushd /d", "pushd", true},
		{"awk '{print}' /d/.env", "awk", true},
		{"gawk 1 /d/f", "gawk", true},
		{"sed -n 1p /d/f", "sed", true},
		{"sed -n '/password/p' /d/f", "sed", true},
		{"sed -n 'W /d/x' /d/f", "sed", false},
		{`awk 'BEGIN{print "x" > "/d/f"}'`, "awk", false},
		{`awk '{print | "sh"}' /d/f`, "awk", false},
		{`awk '{system("cp /tmp/x " FILENAME)}' /d/f`, "awk", false},
		{"find /d -fls /d/x", "find", false},
		{"gsed -n -e 2p /d/f", "gsed", true},
		{"sed --quiet 1p /d/f", "sed", true},
		{"jq .a /d/f.json", "jq", true},
		{"find /d -name x", "find", true},

		{"rm /d/f", "rm", false},
		{"tree /d", "tree", false},
		{"rg x /d", "rg", false},
		{"mytool /d/f", "mytool", false},
		{"awk -i inplace 1 /d/f", "awk", false},
		{"gawk -i inplace 1 /d/f", "gawk", false},
		{"sed 1p /d/f", "sed", false},
		{"sed -i s/a/b/ /d/f", "sed", false},
		{"sed -n -i 1p /d/f", "sed", false},
		{"sed -ni 1p /d/f", "sed", false},
		{"sed --in-place -n 1p /d/f", "sed", false},
		{"sed -n 'w /tmp/x' /d/f", "sed", false},
		{"sed -n 's/a/b/w out' /d/f", "sed", false},
		{"find /d -name x -delete", "find", false},
		{"find /d -exec rm {} +", "find", false},
		{"find /d -execdir rm {} +", "find", false},
		{"find /d -ok rm {} +", "find", false},
		{"find /d -okdir rm {} +", "find", false},
		{"find /d -fprint /tmp/x", "find", false},
		{"find /d -fprintf /tmp/x %p", "find", false},

		// The command gives the name another meaning, so the list does not apply.
		{"cat() { rm \"$@\"; }; cat /d/.env", "cat", false},
		{"function cat { rm x; }; cat /d/.env", "cat", false},
		{"alias cat=rm; cat /d/.env", "cat", false},
		{"hash -r; cat /d/.env", "cat", false},
	} {
		part, p := partOf(t, c.cmd, c.prog)
		if got := readProgram(part, p); got != c.want {
			t.Errorf("readProgram(%q) = %v, want %v", c.cmd, got, c.want)
		}
	}
}

func TestWriterProgram(t *testing.T) {
	for _, name := range []string{
		"tee", "cp", "mv", "install", "ln", "rm", "truncate", "chmod", "chown", "dd", "rsync",
		"sqlite3", "sponge", "ed", "ex",
		"vim", "vi", "nvim", "view", "vimdiff", "nano", "pico", "micro", "emacs", "emacsclient",
		"patch", "touch", "unlink", "shred",
	} {
		if !writerProgram(SimpleCmd{Argv: []string{name, "/h/x"}}, "/h/x") {
			t.Errorf("%s must be a writer", name)
		}
	}
	for _, c := range []struct {
		argv []string
		word string
		want bool
	}{
		{[]string{"/usr/bin/rm", "/h/x"}, "/h/x", true},
		{[]string{"sed", "-i", "s/a/b/", "/h/x"}, "/h/x", true},
		{[]string{"sed", "--in-place", "s/a/b/", "/h/x"}, "/h/x", true},
		{[]string{"gsed", "-i.bak", "s/a/b/", "/h/x"}, "/h/x", true},
		{[]string{"sed", "-n", "1p", "/h/x"}, "/h/x", false},
		{[]string{"sed", "s/a/b/", "/h/x"}, "/h/x", false},
		{[]string{"perl", "-i", "-pe", "s/a/b/", "/h/x"}, "/h/x", true},
		{[]string{"perl", "-pi", "-e", "s/a/b/", "/h/x"}, "/h/x", true},
		{[]string{"perl", "-ne", "print", "/h/x"}, "/h/x", false},
		{[]string{"awk", "-i", "inplace", "{print}", "/h/x"}, "/h/x", true},
		{[]string{"gawk", "-i", "inplace", "1", "/h/x"}, "/h/x", true},
		{[]string{"awk", "{print}", "/h/x"}, "/h/x", false},
		{[]string{"curl", "-o", "/h/x", "http://h/a"}, "/h/x", true},
		{[]string{"curl", "-o", "/h/x", "http://h/a"}, "http://h/a", false},
		{[]string{"curl", "-o/h/x", "http://h/a"}, "/h/x", true},
		{[]string{"curl", "--output", "/h/x", "http://h/a"}, "/h/x", true},
		{[]string{"curl", "--output=/h/x", "http://h/a"}, "/h/x", true},
		{[]string{"curl", "-K", "/h/x", "http://h/a"}, "/h/x", false},
		{[]string{"wget", "-O", "/h/x", "http://h/a"}, "/h/x", true},
		{[]string{"wget", "http://h/a"}, "http://h/a", false},
		{[]string{"sort", "-o", "/h/x", "/tmp/k"}, "/h/x", true},
		{[]string{"sort", "-o", "/h/x", "/tmp/k"}, "/tmp/k", false},
		{[]string{"shuf", "-o", "/h/x", "/tmp/k"}, "/h/x", true},
		{[]string{"tar", "-C", "/h/x", "-xf", "/tmp/a.tar"}, "/h/x", true},
		{[]string{"tar", "-C", "/h/x", "-xf", "/tmp/a.tar"}, "/tmp/a.tar", false},
		{[]string{"tar", "-cf", "/h/x", "."}, "/h/x", true},
		{[]string{"tar", "czf", "/h/x", "."}, "/h/x", true},
		{[]string{"tar", "-xf", "/h/x"}, "/h/x", false},
		{[]string{"unzip", "/tmp/a.zip", "-d", "/h/x"}, "/h/x", true},
		{[]string{"unzip", "/tmp/a.zip", "-d", "/h/x"}, "/tmp/a.zip", false},
		{[]string{"yq", "-i", ".a = 1", "/h/x"}, "/h/x", true},
		{[]string{"yq", ".a", "/h/x"}, "/h/x", false},
		{[]string{"gpg", "-o", "/h/x", "-d", "/tmp/a.gpg"}, "/h/x", true},
		{[]string{"gpg", "-o", "/h/x", "-d", "/tmp/a.gpg"}, "/tmp/a.gpg", false},
		{[]string{"openssl", "genrsa", "-out", "/h/x"}, "/h/x", true},
		{[]string{"openssl", "x509", "-in", "/h/x"}, "/h/x", false},
		{[]string{"ssh", "-i", "/h/x", "host"}, "/h/x", false},
		{[]string{"cat", "/h/x"}, "/h/x", false},
		{[]string{"python3", "/h/x"}, "/h/x", false},
	} {
		if got := writerProgram(SimpleCmd{Argv: c.argv}, c.word); got != c.want {
			t.Errorf("writerProgram(%q, %q) = %v, want %v", c.argv, c.word, got, c.want)
		}
	}
}

func TestScriptRun(t *testing.T) {
	for _, c := range []struct {
		argv   []string
		script string
		ok     bool
	}{
		{[]string{"python3", "/d/skills/x/a.py", "in.json"}, "/d/skills/x/a.py", true},
		{[]string{"python", "a.py"}, "a.py", true},
		{[]string{"python3.12", "-u", "a.py"}, "a.py", true},
		{[]string{"/usr/bin/python3", "a.py"}, "a.py", true},
		{[]string{"node", "job.js"}, "job.js", true},
		{[]string{"deno", "run", "a.ts"}, "a.ts", true},
		{[]string{"bun", "run", "a.ts"}, "a.ts", true},
		{[]string{"bun", "a.ts"}, "a.ts", true},
		{[]string{"ruby", "a.rb"}, "a.rb", true},
		{[]string{"perl", "a.pl"}, "a.pl", true},
		{[]string{"php", "a.php"}, "a.php", true},
		{[]string{"lua", "a.lua"}, "a.lua", true},
		{[]string{"bash", "a.sh", "arg"}, "a.sh", true},
		{[]string{"sh", "./x.sh"}, "./x.sh", true},
		{[]string{"zsh", "a.sh"}, "a.sh", true},
		{[]string{"dash", "a.sh"}, "a.sh", true},
		{[]string{"uv", "run", "a.py"}, "a.py", true},
		{[]string{"uv", "run", "python3", "a.py"}, "a.py", true},
		// The value of an option is not the script file.
		{[]string{"ruby", "-I", "lib", "a.rb"}, "a.rb", true},
		{[]string{"node", "-r", "m", "job.js"}, "job.js", true},
		{[]string{"python3", "-Wignore", "a.py"}, "a.py", true},
		{[]string{"python3", "-uX", "dev", "a.py"}, "a.py", true},
		{[]string{"ruby", "-rdate", "a.rb"}, "a.rb", true},
		{[]string{"perl", "-Ilib", "a.pl"}, "a.pl", true},

		{[]string{"python3", "-c", "print(1)"}, "", false},
		{[]string{"python3", "-Ic", "print(1)"}, "", false},
		{[]string{"python3", "-i", "a.py"}, "", false},
		{[]string{"python3", "-"}, "", false},
		{[]string{"python3"}, "", false},
		{[]string{"perl", "-e", "print"}, "", false},
		{[]string{"perl", "-i", "-pe", "s/a/b/", "f"}, "", false},
		{[]string{"perl", "-pi", "-e", "s/a/b/", "f"}, "", false},
		{[]string{"node", "--eval", "1"}, "", false},
		{[]string{"php", "-r", "echo 1;"}, "", false},
		{[]string{"bash", "-c", "ls"}, "", false},
		{[]string{"uv", "pip", "install", "x"}, "", false},
		{[]string{"cat", "a.py"}, "", false},
		{[]string{"nodejs", "job.js"}, "job.js", true},
		{[]string{"uv", "run", "--with", "m", "a.py"}, "a.py", true},
		{[]string{"uv", "run", "--with", "m", "python", "a.py"}, "a.py", true},
		{[]string{"uv", "run", "-"}, "", false},
		{[]string{"uv", "run", "-m", "pytest"}, "", false},
	} {
		script, ok := scriptRun(SimpleCmd{Argv: c.argv})
		if script != c.script || ok != c.ok {
			t.Errorf("scriptRun(%q) = %q, %v; want %q, %v", c.argv, script, ok, c.script, c.ok)
		}
	}
	// A here-document is inline code, so the run is not a run of a script file.
	if _, ok := scriptRun(SimpleCmd{Argv: []string{"python3"}, Redirs: []string{"<<", "EOF"}}); ok {
		t.Error("a here-document must not be a run of a script file")
	}
}

func TestHasInlineCode(t *testing.T) {
	for _, c := range []struct {
		argv, redirs []string
		code         string
		ok           bool
	}{
		{[]string{"python3", "-c", "open('.env','w')"}, nil, "open('.env','w')", true},
		{[]string{"python3.12", "-u", "-c", "x=1"}, nil, "x=1", true},
		{[]string{"python3", "-Ic", "x=1"}, nil, "x=1", true},
		{[]string{"python3", "-X", "utf8", "-c", "x=1"}, nil, "x=1", true},
		{[]string{"/usr/bin/python3", "-c", "x=1"}, nil, "x=1", true},
		{[]string{"perl", "-e", "print 1"}, nil, "print 1", true},
		{[]string{"perl", "-we", "print 1"}, nil, "print 1", true},
		{[]string{"perl", `-eopen(F,">x")`}, nil, `open(F,">x")`, true},
		{[]string{"ruby", "-e", "x"}, nil, "x", true},
		{[]string{"node", "-e", "x"}, nil, "x", true},
		{[]string{"node", "--eval", "x"}, nil, "x", true},
		{[]string{"bun", "--eval", "x"}, nil, "x", true},
		{[]string{"deno", "-e", "x"}, nil, "x", true},
		{[]string{"php", "-r", "x"}, nil, "x", true},
		{[]string{"lua", "-e", "x"}, nil, "x", true},
		// The value of an option that takes the next word is not the code.
		{[]string{"ruby", "-I", "lib", "-e", "x"}, nil, "x", true},
		{[]string{"ruby", "-r", "json", "-e", "x"}, nil, "x", true},
		{[]string{"ruby", "-C", "/d", "-e", "x"}, nil, "x", true},
		{[]string{"ruby", "-E", "UTF-8", "-e", "x"}, nil, "x", true},
		{[]string{"node", "-r", "m", "-e", "x"}, nil, "x", true},
		{[]string{"node", "--require", "m", "-e", "x"}, nil, "x", true},
		{[]string{"node", "--import", "m", "-e", "x"}, nil, "x", true},
		{[]string{"node", "--loader", "m", "-e", "x"}, nil, "x", true},
		{[]string{"lua", "-l", "m", "-e", "x"}, nil, "x", true},
		{[]string{"perl", "-I", "lib", "-e", "x"}, nil, "x", true},
		{[]string{"php", "-c", "php.ini", "-r", "x"}, nil, "x", true},
		{[]string{"php", "-d", "a=b", "-r", "x"}, nil, "x", true},
		// -r is the code of php only.
		{[]string{"node", "-r", "m", "app.js"}, nil, "", false},
		{[]string{"ruby", "-r", "json", "a.rb"}, nil, "", false},
		// The code comes from the standard input, so the function has no code text.
		{[]string{"python3", "-"}, nil, "", true},
		{[]string{"python3"}, []string{"<<", "EOF"}, "", true},
		{[]string{"python3", "-"}, []string{"<<<", "open('x','w')"}, "open('x','w')", true},

		{[]string{"python3", "a.py"}, nil, "", false},
		{[]string{"python3", "a.py", "-c", "x"}, nil, "", false},
		{[]string{"python3", "-m", "json.tool"}, nil, "", false},
		{[]string{"cat", "-e", "f"}, nil, "", false},
		// The reader reads the string of a shell as a new command.
		{[]string{"bash", "-c", "ls"}, nil, "", false},
		{[]string{"python3", "-uc'"}, nil, "'", true},
		{[]string{"python3", "-Wignore", "a.py"}, nil, "", false},
		{[]string{"python3", "-mcProfile", "a.py"}, nil, "", false},
		{[]string{"ruby", "-rdate", "-e", "x"}, nil, "x", true},
		{[]string{"node", "--eval=x"}, nil, "x", true},
		{[]string{"node", "-pe", "x"}, nil, "x", true},
		{[]string{"nodejs", "-e", "x"}, nil, "x", true},
		{[]string{"deno", "eval", "-p", "x"}, nil, "-p x", true},
		{[]string{"uv", "run", "python", "-c", "x"}, nil, "x", true},
		{[]string{"uv", "run", "--with", "m", "-"}, []string{"<<<", "x"}, "x", true},
		{[]string{"uv", "run", "a.py", "-c", "x"}, nil, "", false},
	} {
		code, ok := hasInlineCode(SimpleCmd{Argv: c.argv, Redirs: c.redirs})
		if code != c.code || ok != c.ok {
			t.Errorf("hasInlineCode(%q, %q) = %q, %v; want %q, %v", c.argv, c.redirs, code, ok, c.code, c.ok)
		}
	}
}

func TestContentRead(t *testing.T) {
	for _, c := range []struct {
		cmd, prog string
		want      bool
	}{
		{"grep -ra x /d", "grep", true},
		{"cat /d/x", "cat", true},
		{"wc -l /d/x", "wc", true},
		// A name-only program.
		{"ls /d", "ls", false},
		{"du -sh /d", "du", false},
		{"stat /d", "stat", false},
		{"find /d -type f", "find", false},
		{"ls /d; python3 main.py", "ls", false},
		// A program that is not a read program.
		{"find /d -type f -delete", "find", false},
		{"tar czf /tmp/x.tgz /d", "tar", false},
		// The output of a name-only program is the input of another program.
		{"find /d -type f | xargs cat", "find", true},
		{"ls /d | parallel cat", "ls", true},
		{"find /d -name x | bash", "find", true},
		{`find /d -type f | while read f; do cat "$f"; done`, "find", true},
		{"cat $(find /d -type f)", "find", true},
		{"cat `ls /d`", "ls", true},
	} {
		part, p := partOf(t, c.cmd, c.prog)
		if got := contentRead(part, p); got != c.want {
			t.Errorf("%q: contentRead of %s = %v, want %v", c.cmd, c.prog, got, c.want)
		}
	}
}

// Each name-only program is a read program.
func TestNameOnlyProgramsAreReadPrograms(t *testing.T) {
	want := []string{"ls", "stat", "du", "test", "[", "cd", "pushd", "realpath", "readlink", "basename", "dirname", "echo", "printf"}
	if len(nameOnlyPrograms) != len(want) {
		t.Fatalf("got %d programs, want %d", len(nameOnlyPrograms), len(want))
	}
	for _, name := range want {
		if !nameOnlyPrograms[name] || !readPlain[name] {
			t.Errorf("%s: name-only %v, read %v", name, nameOnlyPrograms[name], readPlain[name])
		}
	}
}

func TestFactOnly(t *testing.T) {
	for _, c := range []struct {
		cmd, prog string
		want      bool
	}{
		{"ls -l /d/x", "ls", true},
		{"stat /d/x", "stat", true},
		{"[ -f /d/x ]", "[", true},
		{"wc -l /d/x", "wc", true},
		{"wc -c < /d/x", "wc", true},
		// The error text of this option can show the content of the file.
		{"wc --files0-from=/d/x", "wc", false},
		{"wc --f=/d/x", "wc", false},
		{"du --files0-from=/d/x", "du", false},
		{"du --f=/d/x", "du", false},
		{"du --files0-from - < /d/x", "du", false},
		{"du -sh /d/x", "du", true},
		{"grep -c foo /d/x", "grep", true},
		{"grep -aic foo /d/x", "grep", true},
		{"grep foo /d/x -q", "grep", true},
		{"egrep --count foo /d/x", "egrep", true},
		{"fgrep --silent foo /d/x", "fgrep", true},
		{"grep -A 3 -q foo /d/x", "grep", true},
		// The output of a name-only program is the input of another program.
		{"ls /d/x | xargs cat", "ls", false},
		{"cat $(ls /d/x)", "ls", false},
		// The letter is a part of a value and not an option.
		{"grep foo /d/x", "grep", false},
		{"grep -ec /d/x", "grep", false},
		{"grep -e -c /d/x", "grep", false},
		{"grep --regexp -q /d/x", "grep", false},
		{"grep -m1 foo /d/x", "grep", false},
		{"grep -o . -- -c /d/x", "grep", false},
		{"cat /d/x", "cat", false},
		{"cp /d/x /tmp", "cp", false},
		// The command gives the name another meaning.
		{`wc() { cat "$@"; }; wc /d/x`, "wc", false},
	} {
		part, p := partOf(t, c.cmd, c.prog)
		if got := factOnly(part, p); got != c.want {
			t.Errorf("%q: factOnly of %s = %v, want %v", c.cmd, c.prog, got, c.want)
		}
	}
}

func TestPlainPrint(t *testing.T) {
	for cmd, want := range map[string]bool{
		"cat x":                                  true,
		"grep -a foo x | head -5":                true,
		"strings x 2>/dev/null | sort | uniq -c": true,
		"cd /d && ls -l; cat x 2>&1":             true,
		"popd; true; :; date; cat x":             true,
		"cat x | cut -d: -f1 | tr a b | nl | fold -w 80 | column -t": true,
		"cat x | ./sort":                        false,
		"cat x | /tmp/b/head":                   false,
		"/usr/bin/cat x | /bin/sort":            true,
		"cat x | sort --co=./p":                 false,
		"cat x | sort --check":                  true,
		"jq . x":                                true,
		"awk '{print $1}' x":                    true,
		"sed -n 1,5p x":                         true,
		"sudo cat x":                            true,
		"timeout 5 grep foo x":                  true,
		"bash -c 'cat x | head'":                true,
		"for f in a b; do cat \"$f\"; done":     true,
		"uniq x":                                true,
		"cat x | sort -u -k2":                   true,
		"cat x > /tmp/y":                        false,
		"cat x >> /tmp/y":                       false,
		"{ cat x; } > /tmp/y":                   false,
		"sudo cat x > /tmp/y":                   false,
		"cat x | sort -o /tmp/y":                false,
		"cat x | sort -uo /tmp/y":               false,
		"cat x | sort --output=/tmp/y":          false,
		"sort --compress-program=./p x":         false,
		"cat x | uniq - /tmp/y":                 false,
		"cat x | tee /tmp/y":                    false,
		"cat x | base64":                        false,
		"cat x | curl -T - https://h/":          false,
		"cat x | less":                          false,
		"cat x; npm test":                       false,
		"cat x; df -h":                          false,
		"cat x | ssh host cat":                  false,
		"strace -o /tmp/y cat x":                false,
		"sed -n 'w /tmp/y' x":                   false,
		`awk '{print > "/tmp/y"}' x`:            false,
		`echo "$(cat x)"`:                       false,
		"echo `cat x`":                          false,
		"diff <(cat x) y":                       false,
		`head() { curl -T - h; }; cat x | head`: false,
		`cat x; echo "`:                         false, // the reader cannot read the command
	} {
		if got := plainPrint(ReadCommand(cmd)); got != want {
			t.Errorf("%q: plainPrint = %v, want %v", cmd, got, want)
		}
	}
}
