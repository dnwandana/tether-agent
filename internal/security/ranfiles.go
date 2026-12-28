package security

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// fileSet holds the files that the parts of one command run. Each map gives, for a name,
// whether a shell runs the file.
type fileSet struct {
	clean map[string]bool // the clean path of each literal word
	odd   map[string]bool // the base name of each word that is not literal
	all   map[string]bool // the base name of each word
	// moved is true when the command has a cd, pushd, or popd, so two paths cannot be
	// compared.
	moved bool
}

// literalFile reports whether the shell reads the word as the name that it shows.
func literalFile(word string) bool {
	return !strings.HasPrefix(word, "~") && !strings.ContainsAny(word, "$`*?[")
}

// bracedVar finds "${NAME}", which is another spelling of "$NAME".
var bracedVar = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// plainVars returns word with "$NAME" in place of each "${NAME}".
func plainVars(word string) string {
	if !strings.Contains(word, "${") {
		return word
	}
	return bracedVar.ReplaceAllString(word, "$$$1")
}

// add records that the command runs the file word.
func (s *fileSet) add(word string, shell bool) {
	word = plainVars(word)
	if word == "" || stdinFile(word) {
		return
	}
	base := path.Base(word)
	s.all[base] = s.all[base] || shell
	if literalFile(word) {
		p := path.Clean(word)
		s.clean[p] = s.clean[p] || shell
	} else {
		s.odd[base] = s.odd[base] || shell
	}
}

// runs reports whether the command runs the file word. shell is true when a shell runs it,
// or when it runs as a program word.
func (s fileSet) runs(word string) (ran, shell bool) {
	if word == "" || word == "/dev/null" {
		return false, false
	}
	word = plainVars(word)
	base := path.Base(word)
	if s.moved || !literalFile(word) {
		shell, ran = s.all[base]
		return ran, shell
	}
	byPath, onPath := s.clean[path.Clean(word)]
	byName, onName := s.odd[base]
	return onPath || onName, byPath || byName
}

// ranFiles returns the files that the parts of p run:
//   - a program word with a path
//   - the script of a shell or of an interpreter
//   - the input of a part that runs its standard input
//
// A later argument of a script does not run.
func ranFiles(p Parsed) fileSet {
	s := fileSet{clean: map[string]bool{}, odd: map[string]bool{}, all: map[string]bool{}}
	// A place is one element of a pipeline.
	type place struct{ pipeline, at int }
	feeds := map[place]bool{} // the elements before a part that runs its standard input
	for i, c := range p.Cmds {
		if len(c.Argv) == 0 {
			continue
		}
		name := partName(c)
		switch name {
		case "cd", "pushd", "popd":
			s.moved = true
		}
		// The first line of the file is not known, so it counts as a text of a shell.
		if strings.Contains(c.Argv[0], "/") {
			s.add(c.Argv[0], true)
		}
		args := c.Argv[1:]
		switch {
		case name == "source" || name == ".":
			if len(args) > 0 {
				s.add(args[0], true)
			}
		case chatShells[name]:
			// scriptFile refuses "bash -e f".
			if file, ok := shellFile(args); ok {
				s.add(file, true)
			}
		default:
			if file, _, ok := scriptFile(c); ok {
				s.add(file, false)
			}
		}
		if !runsStdin(p, i) {
			continue
		}
		shell := runsShell(c)
		for _, file := range inputFiles(statementRedirs(p, i)) {
			s.add(file, shell)
		}
		if c.pipeAt > 0 {
			at := place{c.pipeline, c.pipeAt - 1}
			feeds[at] = feeds[at] || shell
		}
	}
	for i, c := range p.Cmds {
		shell, fed := feeds[place{c.pipeline, c.pipeAt}]
		if !fed || partName(c) != "cat" {
			continue
		}
		for _, a := range c.Argv[1:] {
			if !strings.HasPrefix(a, "-") {
				s.add(a, shell)
			}
		}
		for _, file := range inputFiles(statementRedirs(p, i)) {
			s.add(file, shell)
		}
	}
	return s
}

// ranPiece is one text that the command runs and that is no part of its own.
type ranPiece struct {
	text    string
	shell   bool // a shell runs the text as it is
	escapes bool // echo or printf writes the text, so its escapes can become characters
}

// echoOption matches a leading option of echo, which is no part of its text.
var echoOption = regexp.MustCompile(`^-[neE]+$`)

// maxPrintf is the most bytes of a printf text that printfText builds.
const maxPrintf = 64 << 10

// printfText returns the text that printf writes for args, with its escapes as they are. When
// the format has another conversion than %s, %b, and %%, it returns the words with a space
// between them.
func printfText(args []string) string {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	joined := strings.Join(args, " ")
	if len(args) == 0 {
		return joined
	}
	var pieces []string // the literal text before each conversion, and after the last one
	var lit strings.Builder
	format, values := args[0], args[1:]
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			lit.WriteByte(format[i])
			continue
		}
		i++
		switch {
		case i < len(format) && format[i] == '%':
			lit.WriteByte('%')
		case i < len(format) && (format[i] == 's' || format[i] == 'b'):
			pieces = append(pieces, lit.String())
			lit.Reset()
		default:
			return joined
		}
	}
	pieces = append(pieces, lit.String())
	var out strings.Builder
	// printf uses the format again until it has no value left.
	for {
		for i, piece := range pieces {
			out.WriteString(piece)
			if i < len(pieces)-1 && len(values) > 0 {
				out.WriteString(values[0])
				values = values[1:]
			}
			if out.Len() > maxPrintf {
				return joined
			}
		}
		if len(values) == 0 || len(pieces) == 1 {
			return out.String()
		}
	}
}

// pipePlace holds the facts of one element of a pipeline for the text that comes from the
// element before it.
type pipePlace struct {
	runs  bool // the element runs the text, or it writes the text to a file that the command runs
	shell bool // a shell runs the text as it is
	same  bool // the element gives the text to the next element with no change
}

// readsPipe reports whether the part p.Cmds[i] reads the element before it in its pipeline. A
// redirect of the input replaces the pipe, and cat reads its input only with no file.
func readsPipe(p Parsed, i int) bool {
	c := p.Cmds[i]
	if c.pipeline == 0 || c.pipeAt == 0 || c.inner > 0 {
		return false
	}
	redirs := statementRedirs(p, i)
	for j := 0; j+1 < len(redirs); j += 2 {
		if op := strings.TrimPrefix(redirs[j], "0"); strings.HasPrefix(op, "<") && op != "<>" && !strings.HasPrefix(op, "<&") {
			return false
		}
	}
	switch partName(c) {
	case "", "echo", "printf":
		return false
	case "cat":
		file := func(a string) bool { return !strings.HasPrefix(a, "-") && !stdinFile(a) }
		return slices.Contains(c.Argv[1:], "-") || slices.ContainsFunc(c.Argv[1:], stdinFile) || !slices.ContainsFunc(c.Argv[1:], file)
	}
	return true
}

// pipedTexts returns, for each pipeline and each of its elements, what happens to the text that
// the element writes. The field same is not set.
func pipedTexts(p Parsed, files fileSet) map[int][]pipePlace {
	places := map[int][]pipePlace{}
	for i, c := range p.Cmds {
		if c.pipeline == 0 {
			continue
		}
		list := places[c.pipeline]
		for len(list) <= c.pipeAt {
			list = append(list, pipePlace{})
		}
		at := &list[c.pipeAt]
		if runsStdin(p, i) {
			at.runs, at.shell = true, at.shell || runsShell(c)
		}
		if readsPipe(p, i) {
			name := partName(c)
			same := name == "cat" || name == "tee"
			at.same = at.same || same
			for _, file := range writtenFiles(p, i) {
				ran, shell := files.runs(file)
				at.runs = at.runs || ran
				at.shell = at.shell || (same && shell)
			}
		}
		places[c.pipeline] = list
	}
	for _, list := range places {
		// Each step reads the facts of the next element, which are already moved.
		var next pipePlace
		for k := len(list) - 1; k >= 0; k-- {
			own := list[k]
			list[k] = pipePlace{runs: next.runs, shell: next.shell}
			next = pipePlace{runs: own.runs || next.runs, shell: own.shell || (own.same && next.shell)}
		}
	}
	return places
}

// ranTexts returns the texts that p runs and that are no part of their own. files is the
// result of ranFiles. The inline code of an interpreter is not here, because hasInlineCode
// gives it. A text that goes through another program than cat and tee is not the text that the
// shell gets, so it has no shell mark.
func ranTexts(p Parsed, files fileSet) []ranPiece {
	places := pipedTexts(p, files)
	var out []ranPiece
	seen := map[ranPiece]bool{}
	add := func(r ranPiece) {
		if r.text != "" && !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	for i, c := range p.Cmds {
		var ran, shell bool
		name := progBase(c)
		if dataProgram(name) {
			for _, file := range writtenFiles(p, i) {
				r, sh := files.runs(file)
				ran, shell = ran || r, shell || sh
			}
			if c.pipeline > 0 {
				at := places[c.pipeline][c.pipeAt]
				ran, shell = ran || at.runs, shell || at.shell
			}
		}
		if runsShell(c) && runsStdin(p, i) {
			ran, shell = true, true
		}
		if !ran {
			continue
		}
		switch name {
		case "echo":
			args := c.Argv[1:]
			for len(args) > 0 && echoOption.MatchString(args[0]) {
				args = args[1:]
			}
			add(ranPiece{strings.Join(args, " "), shell, true})
		case "printf":
			add(ranPiece{printfText(c.Argv[1:]), shell, true})
		default:
			add(ranPiece{c.hdoc, shell, false})
			add(ranPiece{hereString(statementRedirs(p, i)), shell, false})
		}
	}
	return out
}

// inputFiles returns the targets of the redirects that give a file as the standard input.
func inputFiles(redirs []string) []string {
	var out []string
	for i := 0; i+1 < len(redirs); i += 2 {
		if redirs[i] == "<" || redirs[i] == "0<" {
			out = append(out, redirs[i+1])
		}
	}
	return out
}

// statementRedirs returns the redirects of the part p.Cmds[i] and of its wrappers, because
// "sudo sh < f" keeps the redirect at sudo.
func statementRedirs(p Parsed, i int) []string {
	out := slices.Clone(p.Cmds[i].Redirs)
	for _, j := range wrappersOf(p, i) {
		out = append(out, p.Cmds[j].Redirs...)
	}
	return out
}

// writtenFiles returns the files that the part p.Cmds[i] writes: the target of each redirect
// that writes a file, and each operand of tee.
func writtenFiles(p Parsed, i int) []string {
	var out []string
	redirs := statementRedirs(p, i)
	for j := 0; j+1 < len(redirs); j += 2 {
		if RedirectWrites(redirs[j : j+2]) {
			out = append(out, redirs[j+1])
		}
	}
	if c := p.Cmds[i]; partName(c) == "tee" {
		for _, a := range c.Argv[1:] {
			if !strings.HasPrefix(a, "-") {
				out = append(out, a)
			}
		}
	}
	return out
}
