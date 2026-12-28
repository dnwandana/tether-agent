package security

import (
	"strings"
	"testing"
)

func TestRunsStdin(t *testing.T) {
	// The test asks about the last part of the command.
	for _, c := range []struct {
		cmd  string
		want bool
	}{
		{"echo id | sh", true},
		{"echo id | sh -v", true},
		{"echo id | sh -s a b", true},
		{"echo id | bash -euo pipefail", true},
		{"echo id | bash /dev/stdin", true},
		{"echo id | timeout 5 bash", true},
		{"echo id | (cd /w && sh)", true},
		{"ls | xargs sh -c 'cat | sh'", true},
		{"source /dev/stdin", true},
		{"echo 1 | python3", true},
		{"python3 - a.json", true},
		{"echo 1 | python3 -v", true},
		{"echo 1 | python3 -X dev", true},
		{"node -", true},
		{"bash /dev/fd/0", true},
		{"bash /proc/self/fd/0", true},
		{"deno run -", true},
		{"deno run -A -", true},
		{"bun run -", true},
		{"echo 1 | perl -wc", true},

		{"sh run.sh", false},
		{"bash /dev/shm/run.sh", false},
		{"python3 /dev/shm/run.py", false},
		{"source /dev/shm/env.sh", false},
		{"python3 -uX dev run.py", false},
		{"python3 --help-all", false},
		{"perl -V:version", false},
		{"perl -wc f.pl", false},
		{"php --modules", false},
		{"deno run a.ts", false},
		{"bun run", false},
		{"bash -o pipefail run.sh", false},
		{"bash +x run.sh", false},
		{"bash -c ''", false},
		{"bash --version", false},
		{"source env.sh", false},
		{"python3 run.py", false},
		{"python3 -X dev run.py", false},
		{"python3 -c ''", false},
		{"python3 -m json.tool", false},
		{"python3 -mjson.tool", false},
		{"python3 -V", false},
		{"python3 -VV", false},
		{"node --version", false},
		{"node --run build", false},
		{"php -m", false},
		{"ls | xargs bash -n", false},
		{"ls | xargs -n1 timeout 5 bash", false},
		{"echo id | docker exec -i web sh", false},
		{"cat f", false},
	} {
		p := ReadCommand(c.cmd)
		if got := runsStdin(p, len(p.Cmds)-1); got != c.want {
			t.Errorf("%q: %v, want %v", c.cmd, got, c.want)
		}
	}
}

func TestShellFile(t *testing.T) {
	for _, c := range []struct {
		args, file string
	}{
		{"f.sh a", "f.sh"}, {"-e f.sh", "f.sh"}, {"-euo pipefail f.sh", "f.sh"}, {"+x f.sh", "f.sh"},
		{"--rcfile rc f.sh", "f.sh"}, {"-- f.sh", "f.sh"},
		{"", ""}, {"-s f.sh", ""}, {"-c id f.sh", ""}, {"-xc id", ""}, {"/dev/stdin", ""}, {"/dev/shm/f", "/dev/shm/f"}, {"-o pipefail", ""},
	} {
		if file, ok := shellFile(strings.Fields(c.args)); file != c.file || ok != (c.file != "") {
			t.Errorf("%q: %q, %v; want %q", c.args, file, ok, c.file)
		}
	}
}

func TestOtherMode(t *testing.T) {
	for _, c := range []struct {
		cmd  string
		want bool
	}{
		{"python3 -mpytest", true}, {"python3.12 -um json.tool", true}, {"python3 -VV", true},
		{"node --test", true}, {"node --run=build", true}, {"node --v8-options", true},
		{"php -m", true}, {"php -i", true}, {"php --ini", true}, {"php -l a.php", true}, {"php -S localhost:1", true},
		{"python3 -u", false}, {"python3 -V", false}, {"python3 a.py -mx", false}, {"python3 -X m", false},
		{"python3 -c 1 -mx", false}, {"node -m", false}, {"node a.js --test", false}, {"perl -m", false},
	} {
		w := strings.Fields(c.cmd)
		if got := otherMode(w[0], w[1:]); got != c.want {
			t.Errorf("%q: %v, want %v", c.cmd, got, c.want)
		}
	}
}

// The short test of a word must agree with prepare, because partName uses it in its place.
func TestPreparedWord(t *testing.T) {
	for ch := range rune(0x250) {
		for _, word := range []string{string(ch), "a" + string(ch) + "b"} {
			if preparedWord(word) && prepare(word) != word {
				t.Errorf("%q: prepare gives %q", word, prepare(word))
			}
		}
	}
	for _, word := range []string{"", "go", "python3.12", "/usr/bin/env", "./run_all-1.sh", "..", "--", "//"} {
		if !preparedWord(word) || prepare(word) != word {
			t.Errorf("%q: prepared %v, prepare gives %q", word, preparedWord(word), prepare(word))
		}
	}
	for _, word := range []string{"SH", "s\\\nh", "ｓｈ", "s\u200bh", "\x1b[0msh"} {
		if preparedWord(word) {
			t.Errorf("%q counts as prepared", word)
		}
	}
}
