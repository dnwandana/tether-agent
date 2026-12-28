package security

import (
	"path"
	"slices"
	"strings"
)

// otherModeOpts holds, for each interpreter, the options that select a mode which does not
// run the standard input. Python is not here, because it takes such a letter in a cluster.
var otherModeOpts = map[string][]string{
	"node": {"--test", "--run", "--v8-options"},
	"php": {"-m", "--modules", "-i", "--info", "--ini", "-l", "--syntax-check", "-S", "--server",
		"--rf", "--rc", "--re", "--ri", "--rz"},
}

// stdinElsewhere holds the wrappers that do not give their standard input to the program
// that they start. xargs reads it, and the others start the program in a container.
var stdinElsewhere = map[string]bool{"xargs": true, "docker": true, "podman": true, "kubectl": true}

// wrappersOf returns the indexes of the wrapper parts that start the part i, the nearest
// first. A shell with -c starts its inner parts one level deeper, so it is not in the list.
func wrappersOf(p Parsed, i int) []int {
	var out []int
	for j := i - 1; j >= 0 && p.Cmds[j].inner > 0 && p.Cmds[j].Depth == p.Cmds[i].Depth; j-- {
		out = append(out, j)
	}
	return out
}

// partName returns the base name of the program of c in the prepared form, or "" for an
// empty command.
func partName(c SimpleCmd) string {
	if len(c.Argv) == 0 {
		return ""
	}
	word := c.Argv[0]
	if !preparedWord(word) {
		word = prepare(word)
	}
	return path.Base(word)
}

// preparedWord reports whether the word has only lowercase ASCII letters, digits, and the
// marks of a path. prepare gives such a word back with no change. The test is much faster than
// prepare, and the reader asks for the name of each part more than one time.
func preparedWord(word string) bool {
	for i := range len(word) {
		ch := word[i]
		if (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') && ch != '/' && ch != '.' && ch != '-' && ch != '_' {
			return false
		}
	}
	return true
}

// runsShell reports whether c is a shell, or a command that reads a file into the shell.
func runsShell(c SimpleCmd) bool {
	name := partName(c)
	return chatShells[name] || name == "source" || name == "."
}

// runsStdin reports whether the part p.Cmds[i] runs the text of its standard input. For
// "uv run", the command that it starts decides.
func runsStdin(p Parsed, i int) bool {
	c := p.Cmds[i]
	if len(c.Argv) == 0 || slices.ContainsFunc(wrappersOf(p, i), func(j int) bool { return stdinElsewhere[partName(p.Cmds[j])] }) {
		return false
	}
	for partName(c) == "uv" {
		in, ok := uvInner(c)
		if !ok {
			return false
		}
		c = in
	}
	name, args := partName(c), c.Argv[1:]
	switch {
	case name == "source" || name == ".":
		return len(args) > 0 && stdinFile(args[0])
	case chatShells[name]:
		first, operands, noRun := shellOptions(args)
		return !noRun && (operands || first >= len(args) || stdinFile(args[first]))
	case inlineInterpreters[name] || pythonName.MatchString(name):
		return interpreterStdin(name, args)
	}
	return false
}

// interpreterStdin reports whether the interpreter name with the arguments args runs the
// text of its standard input.
func interpreterStdin(name string, args []string) bool {
	if otherMode(name, args) {
		return false
	}
	key := interpKey(name)
	run := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-":
			return true
		case a == "--":
			return i+1 >= len(args) || args[i+1] == "-" || stdinFile(args[i+1])
		case a == "--version" || a == "-V" || a == "--help" || a == "-h" || (a == "-v" && key != "python"):
			// For Python, -v only prints the imports.
			return false
		case takesNext(key, a):
			i++
		case strings.HasPrefix(a, "-"):
			if _, _, ok := codeOption(key, a); ok {
				return false
			}
		case hasRunWord(key) && !run && a == "run":
			run = true
		default:
			return stdinFile(a)
		}
	}
	// "deno run" with no file does not read its standard input.
	return !run
}

// shellOptions reads the options of a shell. first is the index of the first operand.
// operands is true with -s, which makes each operand an argument. noRun is true when the
// shell reads no script: it has -c, or it only prints its version or help.
func shellOptions(args []string) (first int, operands, noRun bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--" || a == "-":
			return i + 1, operands, false
		case a == "--version" || a == "--help":
			return i, operands, true
		case a == "--rcfile" || a == "--init-file" || a == "--emulate":
			i++
		case strings.HasPrefix(a, "--"):
		case len(a) > 1 && (a[0] == '-' || a[0] == '+'):
			next := i
			for _, ch := range a[1:] {
				switch {
				case ch == 'o' || ch == 'O':
					next++
				case ch == 'c' && a[0] == '-':
					return i, operands, true
				case ch == 's' && a[0] == '-':
					operands = true
				}
			}
			i = next
		default:
			return i, operands, false
		}
	}
	return len(args), operands, false
}

// shellFile returns the script file of a shell: the first operand, when the shell has no -c
// and does not read its standard input.
func shellFile(args []string) (file string, ok bool) {
	first, operands, noRun := shellOptions(args)
	if noRun || operands || first >= len(args) || stdinFile(args[first]) {
		return "", false
	}
	return args[first], true
}

// otherMode reports whether an option before the first operand selects another mode of the
// interpreter name, for example "python3 -m" or "php -l".
func otherMode(name string, args []string) bool {
	key := interpKey(name)
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-" || a == "--" || !strings.HasPrefix(a, "-") {
			return false
		}
		if key == "python" && isShortCluster(a) && pythonMode(a) {
			return true
		}
		// "python3 --help-all" and "perl -V:version" only print.
		if strings.HasPrefix(a, "--help") || (key == "perl" && strings.HasPrefix(a, "-V")) {
			return true
		}
		if opt, _, _ := strings.Cut(a, "="); slices.Contains(otherModeOpts[key], opt) {
			return true
		}
		if takesNext(key, a) {
			i++
		} else if _, _, ok := codeOption(key, a); ok {
			return false
		}
	}
	return false
}

// pythonMode reports whether the short options of Python in a run a module, or print the
// full version. The letters c, X, and W take the rest of the word as their value.
func pythonMode(a string) bool {
	for _, ch := range a[1:] {
		switch ch {
		case 'm':
			return true
		case 'V':
			if len(a) > 2 {
				return true
			}
		case 'c', 'X', 'W':
			return false
		}
	}
	return false
}
