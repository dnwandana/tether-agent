package security

import (
	"slices"
	"strings"
	"testing"
)

func TestRanFiles(t *testing.T) {
	for _, c := range []struct {
		cmd, word  string
		ran, shell bool
	}{
		// Each form that runs a file.
		{"python3 f a", "f", true, false},
		{"uv run f.py", "f.py", true, false},
		{"bash -euo pipefail f", "f", true, true},
		{". f", "f", true, true},
		{"source ./f", "f", true, true},
		{"chmod 755 f && ./f", "f", true, true},
		{"sudo sh f", "f", true, true},
		{"sh < f", "f", true, true},
		{"timeout 5 sh < f", "f", true, true},
		{"python3 - < f", "f", true, false},
		{"cat f | sh", "f", true, true},
		{"cat < f | python3", "f", true, false},
		{"bash -c 'sh f'", "f", true, true},
		// Two literal words with no cd: the clean paths decide.
		{"bash scripts/run.sh", "docs/run.sh", false, false},
		{"bash ./docs/../scripts/run.sh", "scripts/run.sh", true, true},
		// A word that is not literal, or a cd: the base names decide.
		{`bash "$D"/run.sh`, "docs/run.sh", true, true},
		{"bash run.sh", "~/run.sh", true, true},
		{`bash "$F"`, "$F", true, true},
		{"cd docs && bash run.sh", "docs/run.sh", true, true},
		// The file is only an argument or an input.
		{"python3 lint.py f", "f", false, false},
		{"python3 sol.py < f", "f", false, false},
		{"python3 -m json.tool f", "f", false, false},
		{"cat f; cat f | head | sh", "f", false, false},
		{"cat f | grep -q x && sh", "f", false, false},
		// /dev/shm is a folder with normal files.
		{"sh /dev/shm/f", "/dev/shm/f", true, true},
		{"python3 /dev/shm/f", "/dev/shm/f", true, false},
		// The value of an option is no option letter.
		{"python3 -Wignore f", "f", true, false},
		{"python3 -uX dev f", "f", true, false},
		{"ruby -rdate f", "f", true, false},
		{"perl -Ilib f", "f", true, false},
		{"python3 -i f", "f", true, false},
		// Two spellings of one variable, and a variable with a literal value.
		{`bash "${F}"`, "$F", true, true},
		{`bash "$F"`, "${F}", true, true},
		{`F=run.sh; bash "$F"`, "run.sh", true, true},
		{"sh < /dev/null", "/dev/null", false, false},
	} {
		p := ReadCommand(c.cmd)
		p.Cmds = resolveVars(p)
		if ran, shell := ranFiles(p).runs(c.word); ran != c.ran || shell != c.shell {
			t.Errorf("%q runs %q: %v, %v; want %v, %v", c.cmd, c.word, ran, shell, c.ran, c.shell)
		}
	}
}

func TestWrittenFileThatRunsIsNoData(t *testing.T) {
	for _, c := range []struct {
		cmd  string
		data bool // the Data mark of the first part
	}{
		{"echo 'rm -rf x' > f; sh f", false},
		{"printf 'rm -rf x' >> f; ./f", false},
		{"cat > f <<'EOF'\nrm -rf x\nEOF\nbash f", false},
		{"tee a.txt run.sh <<'EOF'\nrm -rf x\nEOF\nbash run.sh", false},
		{`echo 'rm -rf x' > "$F"; bash "$F"`, false},
		{"echo 'rm -rf x' > notes.md", true},
		{"echo 'rm -rf x' > notes.md; cat notes.md", true},
		{"echo 'rm -rf x' > notes.md; python3 lint.py notes.md", true},
		{"echo 'rm -rf x' > docs/run.sh; bash scripts/run.sh", true},
		{"echo 'rm -rf x' > /dev/null; bash run.sh", true},
	} {
		p := ReadCommand(c.cmd)
		if !p.Read || p.Cmds[0].Data != c.data || strings.Contains(p.View, "rm -rf x") == c.data {
			t.Errorf("%q: read %v, data %v, view %q", c.cmd, p.Read, p.Cmds[0].Data, p.View)
		}
	}
	// The tee has no text of its own here, and its second operand runs.
	p := ReadCommand("echo hi | tee a.txt run.sh; bash run.sh")
	if !p.Read || p.Cmds[1].Data {
		t.Errorf("tee: read %v, data %v", p.Read, p.Cmds[1].Data)
	}
}

func TestRanText(t *testing.T) {
	type piece struct {
		text  string
		shell bool
	}
	for _, c := range []struct {
		cmd  string
		want []piece
	}{
		// A file that the command writes and runs.
		{"echo 'a  b' c > f; sh f", []piece{{"a  b c", true}}},
		{"cat > x.py <<'EOF'\nprint(1)\nEOF\npython3 x.py", []piece{{"print(1)\n", false}}},
		{"cat > f <<< id; sh f", []piece{{"id", true}}},
		{"echo hi | tee a.txt run.sh; bash run.sh", []piece{{"hi", true}}},
		{"sudo tee f <<EOF\nid\nEOF\nsh f", []piece{{"id\n", true}}},
		{`bash -c "echo id > f; sh f"`, []piece{{"id", true}}},
		// The text in a pipeline before the shell or the interpreter.
		{"echo -n -e 'id' | sh", []piece{{"id", true}}},
		{`printf '%s\n' id | sudo sh`, []piece{{`id\n`, true}}},
		{`printf -- '%s\n' a 'b c' > f; sh f`, []piece{{`a\nb c\n`, true}}},
		{"printf %s re boot | sh", []piece{{"reboot", true}}},
		{"printf '%d %s' 1 a | sh", []piece{{"%d %s 1 a", true}}},
		{"echo hi | cat > f; sh f", []piece{{"hi", true}}},
		{"echo hi | sudo cat - > f; sh f", []piece{{"hi", true}}},
		{"echo hi | sed s/a/b/ > f; sh f", []piece{{"hi", false}}},
		{"echo hi | cat other > f; sh f", nil},
		// A program between the text and the shell reads the text as data.
		{"echo hi | python3 gen.py | sh", []piece{{"hi", false}}},
		{"echo hi | tee log | cat | sh", []piece{{"hi", true}}},
		// Equal texts count one time.
		{"{ sh; sh; sh; } <<< id", []piece{{"id", true}}},
		{"echo 1 | tr a b | python3", []piece{{"1", false}}},
		{"cat <<EOF | sh\nid\nEOF", []piece{{"id\n", true}}},
		// The here-document and the here-string of a shell.
		{"sh <<< id", []piece{{"id", true}}},
		{"sudo bash <<EOF\nid\nEOF", []piece{{"id\n", true}}},
		{"echo a > f; echo b | sh; sh f", []piece{{"a", true}, {"b", true}}},
		// Text that does not run, or that the inline code functions read.
		{"echo a > notes.md; cat notes.md", nil},
		{`echo "reboot needed" | tee log; python3 - <<EOF` + "\n1\nEOF", nil},
		{"echo a | grep -q a && sh f", nil},
		{"echo a | xargs sh", nil},
		{"python3 - <<EOF\n1\nEOF", nil},
		// The reader cannot read the command.
		{`echo a | sh; echo "x`, nil},
	} {
		var got []piece
		for _, r := range ReadCommand(c.cmd).ranText {
			got = append(got, piece{r.text, r.shell})
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%q: %+v, want %+v", c.cmd, got, c.want)
		}
	}
	long := Classify("echo id | sh; echo "+strings.Repeat("a ", 600), ClassifyOpts{Workdir: "/w"})
	if long.Parsed.Read || long.Parsed.ranText != nil {
		t.Errorf("more than 512 words: read %v, %+v", long.Parsed.Read, long.Parsed.ranText)
	}
}
