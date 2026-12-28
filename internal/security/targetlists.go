package security

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// readPlain holds the programs that only read the files that they get as words. The target
// rule does not treat such a word as a write. A program is not on the list when one option
// makes it write a file or run a program: "tree -o" writes a file and "rg --pre" runs a
// program, so both stay off the list.
var readPlain = map[string]bool{
	"cat": true, "head": true, "tail": true, "less": true, "more": true,
	"grep": true, "egrep": true, "fgrep": true, "ls": true, "stat": true, "file": true,
	"wc": true, "diff": true, "cmp": true, "sha256sum": true, "sha1sum": true,
	"md5sum": true, "shasum": true, "md5": true, "du": true, "realpath": true,
	"readlink": true, "basename": true, "dirname": true, "test": true, "[": true,
	"echo": true, "printf": true, "cd": true, "pushd": true, "jq": true,
}

// nameOnlyPrograms holds the read programs that give only the name of a file or facts about
// it, and never its content. Each member is also in readPlain.
var nameOnlyPrograms = map[string]bool{
	"ls": true, "stat": true, "du": true, "test": true, "[": true, "cd": true, "pushd": true,
	"realpath": true, "readlink": true, "basename": true, "dirname": true, "echo": true, "printf": true,
}

// contentRead is true when c is a read program that reads the content of its files. A
// name-only program, and a find that only reads, count as a content read when another program
// can read their output.
func contentRead(c SimpleCmd, p Parsed) bool {
	if !readProgram(c, p) {
		return false
	}
	if name := progBase(c); (!nameOnlyPrograms[name] && name != "find") || listsFromFile(c) {
		return true
	}
	return c.Depth > 0 || outputIsInput(c, p)
}

// outputIsInput is true when another program can read the output of c: the command text has a
// substitution, or it has a pipe and a later part takes words or code from its input. The
// function reads the text because the parsed command does not keep the pipe of a part.
func outputIsInput(c SimpleCmd, p Parsed) bool {
	if strings.Contains(p.text, "$(") || strings.Contains(p.text, "`") || strings.Contains(p.text, "<(") {
		return true
	}
	if !strings.Contains(p.text, "|") {
		return false
	}
	i := slices.IndexFunc(p.Cmds, func(o SimpleCmd) bool { return slices.Equal(o.Argv, c.Argv) })
	if i < 0 {
		return false
	}
	return slices.ContainsFunc(p.Cmds[i+1:], func(o SimpleCmd) bool {
		name := progBase(o)
		return name == "xargs" || name == "parallel" || name == "read" || interpreterName(name)
	})
}

// printPrograms holds the programs that only print a file or facts about a file. A use of
// state.db by an argument word of such a program is not a core hit when the full command only
// prints.
var printPrograms = map[string]bool{
	"cat": true, "head": true, "tail": true, "grep": true, "wc": true, "stat": true,
	"ls": true, "file": true, "strings": true, "sha256sum": true, "du": true,
}

// printProgram is true when the program of c is a print program and the command does not
// give the name another meaning.
func printProgram(c SimpleCmd, p Parsed) bool {
	return plainProgram(c, p) && printPrograms[progBase(c)]
}

// plainProgram is true when c has a program and the command does not give its name another
// meaning with a function, an alias, or a change of the program lookup.
func plainProgram(c SimpleCmd, p Parsed) bool {
	return len(c.Argv) > 0 && !p.lookupChanged && !p.shadowed[progBase(c)] && !p.shadowed[c.Argv[0]]
}

// systemProgram is true when the program word of c has no folder, or a system folder. A program
// in another folder can be a different one with the same name.
func systemProgram(c SimpleCmd) bool {
	return len(c.Argv) > 0 && slices.Contains(systemFolders, strings.TrimSuffix(c.Argv[0], progBase(c)))
}

// listsFromFile is true when wc or du reads the names of its files from a file. Its error text
// then shows the content of that file.
func listsFromFile(c SimpleCmd) bool {
	if name := progBase(c); name != "wc" && name != "du" {
		return false
	}
	for _, a := range c.Argv[1:] {
		if a == "--" {
			return false
		}
		// GNU accepts a short form of --files0-from, and no other long option starts with "--f".
		if strings.HasPrefix(a, "--f") {
			return true
		}
	}
	return false
}

// factOnly is true when c gives only a fact about its files and never their content: a
// name-only program whose output no other program reads, wc, or a grep that only counts or only
// tells whether a line matches.
func factOnly(c SimpleCmd, p Parsed) bool {
	if !plainProgram(c, p) || !systemProgram(c) || listsFromFile(c) {
		return false
	}
	switch name := progBase(c); name {
	case "wc":
		return true
	case "grep", "egrep", "fgrep":
		return grepGivesFact(c.Argv[1:])
	default:
		return nameOnlyPrograms[name] && !contentRead(c, p)
	}
}

// grepGivesFact is true when an option of grep in args makes it count the lines or tell only
// whether a line matches. The value of another option is not an option.
func grepGivesFact(args []string) bool {
	fact := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return fact
		case a == "--count" || a == "--quiet" || a == "--silent":
			fact = true
		case strings.HasPrefix(a, "--"):
			// GNU accepts a short form of a long option, so the next word can be its value.
			if !strings.Contains(a, "=") && slices.ContainsFunc(grepLongValues, func(l string) bool { return strings.HasPrefix(l, a) }) {
				i++
			}
		case isShortCluster(a):
			for j := 1; j < len(a); j++ {
				if a[j] == 'c' || a[j] == 'q' {
					fact = true
				}
				if strings.IndexByte("efmABCdD", a[j]) >= 0 {
					if j+1 == len(a) {
						i++
					}
					break
				}
			}
		}
	}
	return fact
}

// filterPrograms holds the programs that only change the text that they print. less and more are
// not here, because "less -o" writes a file.
var filterPrograms = map[string]bool{
	"sort": true, "uniq": true, "cut": true, "tr": true, "jq": true, "column": true, "nl": true, "fold": true,
}

// plainPrint is true when the full command only prints: each program is a print program, a
// name-only program, or a filter, no part writes a file, and the text has no substitution.
func plainPrint(p Parsed) bool {
	if !p.Read || slices.ContainsFunc([]string{"$(", "`", "<(", ">("}, func(s string) bool { return strings.Contains(p.text, s) }) {
		return false
	}
	return !slices.ContainsFunc(p.Cmds, func(c SimpleCmd) bool { return !printsOnly(c, p) })
}

// printsOnly is true when the part c of a command writes no file and sends its text only to the
// output of the command. A wrapper passes, because the parts that it runs are tested too. A
// wrapper that runs them on another host sends its input away. A program or a wrapper that is
// not in a system folder does not pass.
func printsOnly(c SimpleCmd, p Parsed) bool {
	if RedirectWrites(c.Redirs) || len(wrapperOutputs(c)) > 0 || !systemProgram(c) {
		return false
	}
	name := progBase(c)
	if c.inner > 0 {
		kind, ok := LookupWrapper(name)
		return !ok || kind != WrapHost
	}
	if !plainProgram(c, p) {
		return false
	}
	args := c.Argv[1:]
	switch name {
	case "sort":
		// GNU accepts a short form of a long option.
		return !slices.ContainsFunc(args, func(a string) bool {
			return clusterHas(a, 'o') || strings.HasPrefix(a, "--o") || strings.HasPrefix(a, "--co")
		})
	case "uniq":
		// The second operand is the output file.
		operands, endOpts := 0, false
		for _, a := range args {
			switch {
			case !endOpts && a == "--":
				endOpts = true
			case endOpts || a == "-" || !strings.HasPrefix(a, "-"):
				operands++
			}
		}
		return operands <= 1
	case "popd", "true", ":", "date":
		return true
	case "awk", "gawk", "sed", "gsed":
		return readProgram(c, p)
	}
	return printPrograms[name] || nameOnlyPrograms[name] || filterPrograms[name]
}

// findWriteArgs holds the arguments that make find run a program or delete a file.
var findWriteArgs = []string{"-delete", "-exec", "-execdir", "-ok", "-okdir"}

// findOutputArgs holds the arguments of find that write the list to the file in the next word.
var findOutputArgs = []string{"-fprint", "-fprint0", "-fprintf", "-fls"}

// sedWriteCmd matches a "w" or "W" command of a sed script. A false hit only removes the
// command from the read list, which is the safe side.
var sedWriteCmd = regexp.MustCompile(`(?:^|[;{}\s0-9$/!])[wW]`)

// awkOutput matches the string after a ">" or ">>" of an awk program: the file of an output
// redirect.
var awkOutput = regexp.MustCompile(`>>?\s*"((?:[^"\\]|\\.)*)"`)

// awkNames holds the names of awk.
var awkNames = map[string]bool{"awk": true, "gawk": true, "mawk": true, "nawk": true}

// wrapperOutput holds the options of a wrapper that write a file, such as a trace or a log of
// the command that the wrapper runs. The log file of script is also its first word that is
// not an option.
var wrapperOutput = map[string][]string{
	"strace": {"-o", "--output"},
	"time":   {"-o", "--output"},
	"script": {"-O", "--log-out", "-I", "--log-in", "-T", "--log-timing", "-B", "--log-io", "-t", "--timing"},
	"ssh":    {"-E"},
}

// writerAlways holds the programs that write to each path word that they get.
var writerAlways = map[string]bool{
	"tee": true, "cp": true, "mv": true, "install": true, "ln": true, "rm": true,
	"truncate": true, "chmod": true, "chown": true, "dd": true, "rsync": true,
	"sqlite3": true, "sponge": true, "ed": true, "ex": true,
	"vim": true, "vi": true, "nvim": true, "view": true, "vimdiff": true,
	"nano": true, "pico": true, "micro": true, "emacs": true, "emacsclient": true,
	"patch": true, "touch": true, "unlink": true, "shred": true,
}

// copyPlainOpts holds the options of cp and install that make no link and no backup. With -t,
// the next word is the destination and each operand is a source. No other option of the table
// changes which operand is the destination.
var copyPlainOpts = map[string]bool{
	"-a": true, "-r": true, "-R": true, "-p": true, "-v": true, "-f": true, "-n": true,
	"-u": true, "-T": true, "-t": true, "--preserve": true, "--": true,
}

// installValueOpts holds the options of install that take a mode, an owner, or a group as
// their value.
var installValueOpts = map[string]bool{
	"-m": true, "--mode": true, "-o": true, "--owner": true, "-g": true, "--group": true,
}

// systemFolders holds the folder part of a program word that systemProgram accepts.
var systemFolders = []string{"", "/bin/", "/usr/bin/"}

// copySources returns the source words of a cp or install command. ok is false when the
// program is another one, when the command gives the name another meaning, when an option is
// not on the tables, when an operand holds "$" or a backtick, or when the command has no
// destination. Each operand is then a destination.
func copySources(c SimpleCmd, p Parsed) (sources []string, ok bool) {
	name := progBase(c)
	if (name != "cp" && name != "install") || !plainProgram(c, p) || !systemProgram(c) {
		return nil, false
	}
	var operands []string
	hasDest := false
	endOpts := false
	for i := 1; i < len(c.Argv); i++ {
		a := c.Argv[i]
		if !endOpts && a == "--" {
			endOpts = true
			continue
		}
		if !endOpts && len(a) > 1 && a[0] == '-' {
			if a == "-t" {
				if i+1 >= len(c.Argv) {
					return nil, false
				}
				i++
				if strings.ContainsAny(c.Argv[i], "$`") {
					return nil, false
				}
				hasDest = true
				continue
			}
			if name == "install" {
				if installValueOpts[a] {
					if i+1 >= len(c.Argv) {
						return nil, false
					}
					i++
					continue
				}
				attached := false
				for _, opt := range []string{"--mode", "--owner", "--group"} {
					if strings.HasPrefix(a, opt+"=") {
						attached = true
						break
					}
				}
				if attached {
					continue
				}
			}
			if !copyPlainOpts[a] {
				return nil, false
			}
			continue
		}
		if strings.ContainsAny(a, "$`") {
			return nil, false
		}
		operands = append(operands, a)
	}
	if hasDest {
		if len(operands) == 0 {
			return nil, false
		}
		return operands, true
	}
	if len(operands) < 2 {
		return nil, false
	}
	return operands[:len(operands)-1], true
}

// outputOpt names the options of a program that take the path of an output. A program that
// is on this table writes only to the value of such an option.
type outputOpt struct {
	short []string // forms such as "-o": the value is the next word or the rest of the word
	long  []string // forms such as "--output": the value is the next word or follows "="
}

var writerOutput = map[string]outputOpt{
	"curl":    {short: []string{"-o"}, long: []string{"--output"}},
	"wget":    {short: []string{"-O"}, long: []string{"--output-document"}},
	"sort":    {short: []string{"-o"}, long: []string{"--output"}},
	"shuf":    {short: []string{"-o"}, long: []string{"--output"}},
	"tar":     {short: []string{"-C"}, long: []string{"--directory"}},
	"unzip":   {short: []string{"-d"}},
	"gpg":     {short: []string{"-o"}, long: []string{"--output"}},
	"openssl": {short: []string{"-out"}},
}

// scriptInterpreters holds the programs that run a script file. The name of a Python version
// such as "python3.12" is tested with pythonName.
var scriptInterpreters = map[string]bool{
	"python": true, "python2": true, "python3": true,
	"node": true, "nodejs": true, "deno": true, "bun": true, "ruby": true, "perl": true, "php": true,
	"lua": true, "bash": true, "sh": true, "zsh": true, "dash": true,
}

// inlineInterpreters holds the programs that run code from an option or from the standard
// input. A shell is not here: the reader reads the "-c" string of a shell as its own part.
var inlineInterpreters = map[string]bool{
	"python": true, "perl": true, "ruby": true, "node": true, "nodejs": true, "deno": true, "bun": true,
	"php": true, "lua": true,
}

var pythonName = regexp.MustCompile(`^python[0-9]*(\.[0-9]+)?$`)

// inlineValueOpts holds, for each interpreter, the options that take the next word as a
// value. That word is not the code and not the script file, so the option list goes on after
// it. The key of Python is "python" for each version.
var inlineValueOpts = map[string][]string{
	"python": {"-X", "-W"},
	"ruby":   {"-I", "-r", "-C", "-E", "--encoding"},
	"node":   {"-r", "--require", "--import", "--loader", "--experimental-loader", "-C", "--conditions"},
	"bun":    {"-r", "--preload"},
	"deno":   {"-c", "--config", "--import-map", "-L", "--log-level"},
	"lua":    {"-l"},
	"perl":   {"-I", "-M", "-m"},
	"php":    {"-c", "-d", "-z", "-t"},
}

// shortValueOpts holds, for each interpreter, the letters of a short option that take the
// rest of the word as their value. No letter after such a letter is an option. The letters K
// and W of ruby take one character, so readCluster has their rule.
var shortValueOpts = map[string]string{
	"python": "mXW",
	"ruby":   "IrCE",
	"deno":   "cL",
	"php":    "cdztfrBREFS",
	"node":   "rC",
	"bun":    "r",
	"lua":    "l",
	"perl":   "IMmi",
}

// uvValueOpts holds the options of uv and of "uv run" that take the next word as a value.
var uvValueOpts = map[string]bool{
	"--with": true, "-w": true, "--with-editable": true, "--with-requirements": true,
	"--python": true, "-p": true, "--env-file": true, "--extra": true, "--group": true,
	"--package": true, "--project": true, "--directory": true, "--index": true,
	"--default-index": true, "--index-url": true, "-i": true, "--extra-index-url": true,
	"--find-links": true, "-f": true, "--cache-dir": true, "--config-file": true,
}

// inlineCodeOpts holds, for each interpreter, the options other than --eval and the letters of
// codeLetters whose next word is code. For php, -c names a php.ini file and -e is a flag, so php
// has only the options of this table.
var inlineCodeOpts = map[string][]string{
	"php":  {"-r", "-B", "-R", "-E"},
	"perl": {"-E"},
	"node": {"-p", "--print"},
	"bun":  {"-p", "--print"},
}

// interpKey returns the key of the interpreter name in the option tables.
func interpKey(name string) string {
	if pythonName.MatchString(name) {
		return "python"
	}
	if name == "nodejs" {
		return "node"
	}
	return name
}

// progBase returns the base name of the program of c, or "" for an empty command.
func progBase(c SimpleCmd) string {
	if len(c.Argv) == 0 {
		return ""
	}
	return filepath.Base(c.Argv[0])
}

// isShortCluster is true for a word of short options such as "-ni".
func isShortCluster(a string) bool {
	return len(a) > 1 && a[0] == '-' && a[1] != '-'
}

// clusterHas is true when the short cluster a has the option letter ch.
func clusterHas(a string, ch byte) bool {
	return isShortCluster(a) && strings.IndexByte(a[1:], ch) >= 0
}

// readProgram is true when the program of c is on the read list with its condition, and the
// command does not give the name another meaning.
func readProgram(c SimpleCmd, p Parsed) bool {
	if !plainProgram(c, p) {
		return false
	}
	name := progBase(c)
	args := c.Argv[1:]
	switch name {
	case "awk", "gawk":
		// The gate does not read a program file. An output redirect, a pipe, and system() can
		// write a file or run a program. A ">" can also be a compare, which only costs a question.
		return !slices.ContainsFunc(args, func(a string) bool {
			return strings.HasPrefix(a, "-i") || strings.HasPrefix(a, "--include") ||
				strings.HasPrefix(a, "-f") || strings.HasPrefix(a, "--file") ||
				strings.HasPrefix(a, "-E") || strings.HasPrefix(a, "--exec") ||
				strings.ContainsAny(a, ">|") || strings.Contains(a, "system")
		})
	case "sed", "gsed":
		return sedReadOnly(args)
	case "find":
		return !slices.ContainsFunc(args, func(a string) bool {
			return slices.Contains(findWriteArgs, a) || strings.HasPrefix(a, "-fprint") || a == "-fls"
		})
	}
	return readPlain[name]
}

// sedParts reads the arguments of a sed command. It returns whether the command is quiet,
// whether it edits in place, and the scripts that it runs. The files are not part of the
// scripts: a path such as "skills/web/x" has "/w" in it.
func sedParts(args []string) (quiet, inplace, unknown bool, scripts []string) {
	var first string
	var haveFirst, haveE bool
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			if !haveFirst && i+1 < len(args) {
				first, haveFirst = args[i+1], true
			}
			i = len(args)
		case a == "--quiet" || a == "--silent":
			quiet = true
		case strings.HasPrefix(a, "--in-place"):
			inplace = true
		case a == "--file" || strings.HasPrefix(a, "--file="):
			// The script is in a file that the gate does not read.
			unknown = true
			if a == "--file" {
				i++
			}
		case a == "--expression":
			haveE = true
			if i+1 < len(args) {
				scripts = append(scripts, args[i+1])
				i++
			}
		case strings.HasPrefix(a, "--expression="):
			haveE = true
			scripts = append(scripts, strings.TrimPrefix(a, "--expression="))
		case strings.HasPrefix(a, "--"):
		case isShortCluster(a):
		cluster:
			for j := 1; j < len(a); j++ {
				switch a[j] {
				case 'n':
					quiet = true
				case 'i':
					inplace = true
				case 'e':
					haveE = true
					if j+1 < len(a) {
						scripts = append(scripts, a[j+1:])
					} else if i+1 < len(args) {
						scripts = append(scripts, args[i+1])
						i++
					}
					break cluster
				case 'f', 'l':
					unknown = unknown || a[j] == 'f'
					if j+1 == len(a) && i+1 < len(args) {
						i++
					}
					break cluster
				}
			}
		default:
			if !haveFirst {
				first, haveFirst = a, true
			}
		}
	}
	if !haveE && haveFirst {
		scripts = []string{first}
	}
	return quiet, inplace, unknown, scripts
}

// sedReadOnly is true for a sed command that is quiet, does not edit in place, has no script
// file, and has no "w" or "W" command in its script.
func sedReadOnly(args []string) bool {
	quiet, inplace, unknown, scripts := sedParts(args)
	if !quiet || inplace || unknown {
		return false
	}
	return !slices.ContainsFunc(scripts, sedWriteCmd.MatchString)
}

// sedScriptFiles returns the files that the w and W commands and the w flag of s can write in
// a sed script. The file name goes to the end of the line. The function takes the text after
// each "w" or "W", so it also returns words that are not files. Such a word only asks when it
// names a protected path, which is the safe side.
func sedScriptFiles(script string) []string {
	var out []string
	seen := map[string]bool{}
	for i := 0; i < len(script); i++ {
		if script[i] != 'w' && script[i] != 'W' {
			continue
		}
		rest := strings.TrimLeft(script[i+1:], " \t")
		if j := strings.IndexByte(rest, '\n'); j >= 0 {
			rest = rest[:j]
		}
		if rest = strings.TrimRight(rest, " \t"); rest != "" && !seen[rest] {
			seen[rest] = true
			out = append(out, rest)
		}
	}
	return out
}

// awkUnescape replaces the escapes of a quote and of a backslash in an awk string.
var awkUnescape = strings.NewReplacer(`\\`, `\`, `\"`, `"`)

// scriptWrites returns the files that the script of a sed or awk command can write. Such a
// file is inside the script word, so it is not a word of the command.
func scriptWrites(c SimpleCmd) []string {
	name := progBase(c)
	var out []string
	seen := map[string]bool{}
	add := func(f string) {
		if f != "" && !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	switch {
	case name == "sed" || name == "gsed":
		_, _, _, scripts := sedParts(c.Argv[1:])
		for _, sc := range scripts {
			for _, f := range sedScriptFiles(sc) {
				add(f)
			}
		}
	case awkNames[name]:
		// Each word is tested, because the program can come after an option with a value.
		for _, a := range c.Argv[1:] {
			for _, m := range awkOutput.FindAllStringSubmatch(a, -1) {
				add(awkUnescape.Replace(m[1]))
			}
		}
	}
	return out
}

// wrapperOutputs returns the files that the wrapper part c writes: the values of the options
// of wrapperOutput, and the log file of script.
func wrapperOutputs(c SimpleCmd) []string {
	names := wrapperOutput[progBase(c)]
	if len(names) == 0 {
		return nil
	}
	got, pos, ok := wrapperOptions(c)
	if !ok {
		return nil
	}
	var out []string
	for _, o := range got {
		if slices.Contains(names, o.name) && o.val != "" {
			out = append(out, o.val)
		}
	}
	if progBase(c) == "script" && len(pos) > 0 {
		out = append(out, pos[0])
	}
	return out
}

// writerProgram is true when the program of c writes to word: the program is a writer for
// each word, or word is the value of an output option of the program.
func writerProgram(c SimpleCmd, word string) bool {
	if len(c.Argv) == 0 {
		return false
	}
	name := progBase(c)
	if writerAlways[name] {
		return true
	}
	args := c.Argv[1:]
	switch name {
	case "sed", "gsed":
		for _, a := range args {
			if strings.HasPrefix(a, "--in-place") || (isShortCluster(a) && sedClusterInplace(a)) {
				return true
			}
		}
		return false
	case "perl":
		return slices.ContainsFunc(args, func(a string) bool {
			return isShortCluster(a) && perlClusterInplace(a)
		})
	case "awk", "gawk":
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-i" && args[i+1] == "inplace" {
				return true
			}
		}
		return false
	case "yq":
		return slices.ContainsFunc(args, func(a string) bool {
			return a == "--inplace" || clusterHas(a, 'i')
		})
	case "tar":
		if tarArchiveIs(args, word) {
			return true
		}
	case "find":
		for i, a := range args {
			if slices.Contains(findOutputArgs, a) && i+1 < len(args) && args[i+1] == word {
				return true
			}
		}
		return false
	}
	if _, ok := wrapperOutput[name]; ok {
		return slices.Contains(wrapperOutputs(c), word)
	}
	opt, ok := writerOutput[name]
	if !ok {
		return false
	}
	return optionValueIs(args, word, opt)
}

// urlFiles holds the options of one URL program whose value is a file or a folder of this
// computer. The program writes the file or sends it.
type urlFiles struct {
	files   string   // the letters of the short options with a file
	folders string   // the letters of the short options with a folder
	values  string   // the letters of the other short options that take a value
	long    []string // the long options with a file
	folder  []string // the long options with a folder
}

var urlFileOpts = map[string]urlFiles{
	"curl": {files: "oTDc", values: "AbCdeEFhHKmPQrtuUwxXyYz",
		long: []string{"--output", "--upload-file", "--dump-header", "--cookie-jar"}, folder: []string{"--output-dir"}},
	"wget": {files: "Ooa", folders: "P", values: "ABDeGiIlQRtTUwX",
		long: []string{"--output-document", "--output-file", "--append-output", "--post-file", "--body-file"}, folder: []string{"--directory-prefix"}},
	"http": {files: "o", values: "abps", long: []string{"--output"}},
}

// urlFile returns the path of a file or folder of this computer that the word of a URL
// program names: an output file, or a file that the program sends. word is an item of
// targetWords. A folder gets a final slash, because the program writes into it.
func urlFile(c SimpleCmd, word string) (file string, ok bool) {
	name := progBase(c)
	opt, ok := urlFileOpts[name]
	if !ok {
		return "", false
	}
	// "@file" and "<file" are the forms of curl for the content of a file. HTTPie writes
	// "name@file".
	if name == "curl" && len(word) > 1 && (word[0] == '@' || word[0] == '<') {
		file, _, _ = strings.Cut(word[1:], ";")
		return file, true
	}
	if i := strings.LastIndex(word, "@"); name == "http" && i >= 0 && !strings.Contains(word, "://") {
		return word[i+1:], true
	}
	args := c.Argv[1:]
	next := func(i int) bool { return i+1 < len(args) && args[i+1] == word }
	for i, a := range args {
		if strings.HasPrefix(a, "--") {
			key, val, eq := strings.Cut(a, "=")
			if !(eq && val == word) && !(!eq && next(i)) {
				continue
			}
			// The programs accept a short form of a long option.
			short := func(l string) bool { return len(key) > 4 && strings.HasPrefix(l, key) }
			if slices.ContainsFunc(opt.long, short) {
				return word, true
			}
			if slices.ContainsFunc(opt.folder, short) {
				return word + "/", true
			}
			continue
		}
		if !isShortCluster(a) {
			continue
		}
		for j := 1; j < len(a) && !strings.ContainsRune(opt.values, rune(a[j])); j++ {
			folder := strings.ContainsRune(opt.folders, rune(a[j]))
			if !folder && !strings.ContainsRune(opt.files, rune(a[j])) {
				continue
			}
			val := a[j+1:]
			if (val == "" && !next(i)) || (val != "" && word != a[2:]) {
				break
			}
			if val == "" {
				val = word
			}
			if folder {
				val += "/"
			}
			return val, true
		}
	}
	return "", false
}

// The options of grep and jq that take a value in the next word.
var (
	grepLongValues = []string{"--regexp", "--file", "--max-count", "--after-context", "--before-context", "--context",
		"--include", "--exclude", "--exclude-from", "--exclude-dir", "--label", "--binary-files", "--directories",
		"--devices", "--group-separator"}
	jqValues = map[string]int{"--arg": 2, "--argjson": 2, "--slurpfile": 2, "--rawfile": 2, "--indent": 1, "-L": 1}
)

// filterOperand reads a grep or jq command. filter is the operand that is a pattern or a
// filter and not a file, and hasFilter is false when an option can give it or when the gate
// cannot tell. searchesFolder is true for a recursive grep with no file operand, which reads
// the current folder.
func filterOperand(c SimpleCmd) (filter string, hasFilter, searchesFolder bool) {
	name := progBase(c)
	grep := name == "grep" || name == "egrep" || name == "fgrep"
	if !grep && name != "jq" {
		return "", false, false
	}
	var operands []string
	byOption, recursive, unclear := false, false, false
	args := c.Argv[1:]
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			operands = append(operands, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			operands = append(operands, a)
			continue
		}
		unclear = unclear || strings.ContainsAny(a, "$`")
		switch {
		case !grep && jqValues[a] > 0:
			i += jqValues[a]
		case !grep:
			byOption = byOption || clusterHas(a, 'f') || a == "--from-file"
		case strings.HasPrefix(a, "--"):
			key, val, eq := strings.Cut(a, "=")
			recursive = recursive || (len(key) > 4 && (strings.HasPrefix("--recursive", key) || strings.HasPrefix("--dereference-recursive", key)))
			long := ""
			for _, l := range grepLongValues {
				if strings.HasPrefix(l, key) && (long == "" || l == key) {
					long = l
				}
			}
			byOption = byOption || long == "--regexp" || long == "--file"
			if long != "" && !eq && i+1 < len(args) {
				i++
				val = args[i]
			}
			recursive = recursive || (long == "--directories" && val == "recurse")
		default:
			for j := 1; j < len(a); j++ {
				recursive = recursive || a[j] == 'r' || a[j] == 'R'
				if !strings.ContainsRune("efmABCdD", rune(a[j])) {
					continue
				}
				byOption = byOption || a[j] == 'e' || a[j] == 'f'
				val := a[j+1:]
				if val == "" && i+1 < len(args) {
					i++
					val = args[i]
				}
				recursive = recursive || (a[j] == 'd' && val == "recurse")
				break
			}
		}
	}
	// xargs adds words that the gate does not see.
	if slices.Contains(c.Via, "xargs") || slices.Contains(c.Via, "parallel") {
		return "", false, false
	}
	files := len(operands)
	if !byOption && files > 0 {
		files--
		filter = operands[0]
		// The shell can make more words of an expansion, and a path is not a common filter.
		hasFilter = !unclear && !strings.ContainsAny(filter, "$`/")
	}
	return filter, hasFilter, recursive && files == 0
}

// sedClusterInplace is true when the short cluster of a sed command has the letter i before
// a letter that takes the rest of the word as its value.
func sedClusterInplace(a string) bool {
	for j := 1; j < len(a); j++ {
		switch a[j] {
		case 'i':
			return true
		case 'e', 'f', 'l':
			return false
		}
	}
	return false
}

// perlClusterInplace is true when the short cluster of a perl command has the letter i before
// a letter that takes the rest of the word as its value.
func perlClusterInplace(a string) bool {
	for j := 1; j < len(a); j++ {
		switch a[j] {
		case 'i':
			return true
		case 'e', 'E', 'M', 'm', 'I', 'F', 'x', 'd', 'D', 'V':
			return false
		}
	}
	return false
}

// optionValueIs is true when word is the value of an output option in args. The value is
// the next word, the rest of a 2-character option, or the text after "=" of a long option.
func optionValueIs(args []string, word string, opt outputOpt) bool {
	for i, a := range args {
		for _, s := range opt.short {
			if a == s {
				if i+1 < len(args) && args[i+1] == word {
					return true
				}
			} else if len(s) == 2 && strings.HasPrefix(a, s) && a[len(s):] == word {
				return true
			}
		}
		for _, l := range opt.long {
			if a == l {
				if i+1 < len(args) && args[i+1] == word {
					return true
				}
			} else if strings.HasPrefix(a, l+"=") && a[len(l)+1:] == word {
				return true
			}
		}
	}
	return false
}

// longOptIs is true when the option a, without its value, is one of the long options, or a short
// form of one. GNU accepts each prefix that fits only one option, and a prefix with one letter
// usually fits more than one.
func longOptIs(a string, long []string) bool {
	key, _, _ := strings.Cut(a, "=")
	return len(key) >= len("--xx") && slices.ContainsFunc(long, func(l string) bool { return strings.HasPrefix(l, key) })
}

// hereOpt tells when a program writes into its current folder.
type hereOpt struct {
	needs      string   // the letter of the extract option, or "" when the program always writes
	needsLong  []string // the long forms of that option
	folder     string   // the letter of the option that names another folder
	folderLong []string // the long forms of that option
	values     string   // the letters of the other options that take a value
}

var hereWriters = map[string]hereOpt{
	"tar":   {needs: "x", needsLong: []string{"--extract", "--get"}, folder: "C", folderLong: []string{"--directory", "--cd"}, values: "fbgHIKLNTVX"},
	"unzip": {folder: "d", values: "P"},
	"cpio":  {needs: "i", needsLong: []string{"--extract"}, folder: "D", folderLong: []string{"--directory"}, values: "CEFHIMOR"},
	"patch": {folder: "d", folderLong: []string{"--directory"}, values: "BDFVYgiopr"},
}

// writesHere is true when c extracts an archive or applies a patch into its current folder, and
// no option names another folder. No word of such a command names the folder.
func writesHere(c SimpleCmd) bool {
	name := progBase(c)
	if name == "git" {
		return gitApplies(c.Argv[1:])
	}
	h, ok := hereWriters[name]
	if !ok {
		return false
	}
	extracts := h.needs == ""
	for i, a := range c.Argv[1:] {
		// The first word of tar can be a cluster with no dash. The values of its letters are
		// the next words, so no letter ends it.
		old := name == "tar" && i == 0 && !strings.HasPrefix(a, "-")
		switch {
		case strings.HasPrefix(a, "--"):
			if longOptIs(a, h.folderLong) {
				return false
			}
			extracts = extracts || longOptIs(a, h.needsLong)
			continue
		case strings.HasPrefix(a, "-"):
			a = a[1:]
		case !old:
			continue
		}
		for _, r := range a {
			letter := string(r)
			if letter == h.folder {
				return false
			}
			extracts = extracts || letter == h.needs
			// The rest of the word is the value of this option.
			if !old && strings.Contains(h.values, letter) {
				break
			}
		}
	}
	return extracts
}

// gitApplies is true when the words of a git command run "apply" in the current folder.
func gitApplies(args []string) bool {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case strings.HasPrefix(a, "-C"):
			return false
		case a == "-c" || a == "--git-dir" || a == "--work-tree" || a == "--namespace":
			i++
		case !strings.HasPrefix(a, "-"):
			return a == "apply"
		}
	}
	return false
}

// tarArchiveIs is true when the tar command creates an archive and word is the archive file.
// The archive file is the word after a cluster that ends in "f".
func tarArchiveIs(args []string, word string) bool {
	creates := false
	for i, a := range args {
		switch {
		case a == "--create":
			creates = true
		case isShortCluster(a) && strings.IndexByte(a[1:], 'c') >= 0:
			creates = true
		case i == 0 && a != "" && a[0] != '-' && strings.IndexByte(a, 'c') >= 0:
			creates = true
		}
	}
	if !creates {
		return false
	}
	for i, a := range args {
		cluster := (isShortCluster(a) || (i == 0 && a != "" && a[0] != '-')) && strings.HasSuffix(a, "f")
		if cluster && i+1 < len(args) && args[i+1] == word {
			return true
		}
		if a == "--file" && i+1 < len(args) && args[i+1] == word {
			return true
		}
		if strings.HasPrefix(a, "--file=") && a[len("--file="):] == word {
			return true
		}
	}
	return false
}

// interpreterName is true when name is the base name of an interpreter that runs a file.
func interpreterName(name string) bool {
	return scriptInterpreters[name] || pythonName.MatchString(name)
}

// scriptRun returns the script file of an interpreter run with no inline code and no edit
// option.
func scriptRun(c SimpleCmd) (script string, ok bool) {
	script, edits, ok := scriptFile(c)
	if !ok || edits {
		return "", false
	}
	return script, true
}

// scriptFile returns the script file of an interpreter run with no inline code. edits is true
// when the interpreter has the option -i: Perl and Ruby then edit a file in place, and Python
// reads more code after the script.
func scriptFile(c SimpleCmd) (script string, edits, ok bool) {
	name := progBase(c)
	if name == "uv" {
		return uvScriptFile(c)
	}
	if !interpreterName(name) {
		return "", false, false
	}
	if _, inline := hasInlineCode(c); inline {
		return "", false, false
	}
	args := c.Argv[1:]
	key := interpKey(name)
	skipRun := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-":
			return "", false, false
		case a == "--eval" || slices.Contains(inlineCodeOpts[key], a):
			return "", false, false
		case takesNext(key, a):
			i++
		case isShortCluster(a) && chatShells[name]:
			if clusterHas(a, 'c') || clusterHas(a, 'e') || clusterHas(a, 'i') {
				return "", false, false
			}
		case isShortCluster(a):
			cl := readCluster(key, a)
			if cl.isCode {
				return "", false, false
			}
			edits = edits || cl.edits
		case strings.HasPrefix(a, "-"):
		case hasRunWord(key) && !skipRun && a == "run":
			skipRun = true
		default:
			return a, edits, true
		}
	}
	return "", false, false
}

// hasRunWord is true for an interpreter whose word "run" comes before the script file.
func hasRunWord(key string) bool {
	return key == "deno" || key == "bun"
}

// uvInner returns the command that "uv run" starts, with the redirects of c. For the
// operand "-", the command is "python -". ok is false for another command of uv and for
// "uv run -m".
func uvInner(c SimpleCmd) (in SimpleCmd, ok bool) {
	args := c.Argv[1:]
	run := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case run && a == "-":
			return SimpleCmd{Argv: append([]string{"python"}, args[i:]...), Redirs: c.Redirs}, true
		case run && (a == "--module" || (isShortCluster(a) && a[1] == 'm')):
			return SimpleCmd{}, false
		case uvValueOpts[a]:
			i++
		case strings.HasPrefix(a, "-"):
		case run:
			return SimpleCmd{Argv: args[i:], Redirs: c.Redirs}, true
		case a == "run":
			run = true
		default:
			return SimpleCmd{}, false
		}
	}
	return SimpleCmd{}, false
}

// uvScriptFile handles "uv run": the command after run is the script file, or an interpreter
// with its own script file.
func uvScriptFile(c SimpleCmd) (script string, edits, ok bool) {
	in, ok := uvInner(c)
	if !ok {
		return "", false, false
	}
	if interpreterName(progBase(in)) {
		return scriptFile(in)
	}
	return in.Argv[0], false, true
}

// hasInlineCode returns the inline code of an interpreter, also behind "uv run". The code is
// the text of "-c" or "-e", the words after "deno eval", or the text of a here-string. An empty
// code with ok true means the code comes from the standard input and is not known.
func hasInlineCode(c SimpleCmd) (code string, ok bool) {
	name := progBase(c)
	if name == "uv" {
		if in, ok := uvInner(c); ok {
			return hasInlineCode(in)
		}
		return "", false
	}
	if !inlineInterpreters[name] && !pythonName.MatchString(name) {
		return "", false
	}
	args := c.Argv[1:]
	if name == "deno" && len(args) > 0 && args[0] == "eval" {
		return strings.Join(args[1:], " "), true
	}
	// Another mode runs no inline code, and the words after it are arguments of that mode.
	if otherMode(name, args) {
		return "", false
	}
	key := interpKey(name)
	run := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-" {
			return hereString(c.Redirs), true
		}
		if takesNext(key, a) {
			i++
			continue
		}
		if code, attached, ok := codeOption(key, a); ok {
			if !attached && i+1 < len(args) {
				code = args[i+1]
			}
			return code, true
		}
		if hasRunWord(key) && !run && a == "run" {
			run = true
			continue
		}
		if !strings.HasPrefix(a, "-") {
			return "", false
		}
	}
	// "deno run" with no file does not read its standard input.
	if run {
		return "", false
	}
	for i := 0; i+1 < len(c.Redirs); i += 2 {
		switch c.Redirs[i] {
		case "<<", "<<-":
			return "", true
		case "<<<":
			return c.Redirs[i+1], true
		}
	}
	return "", false
}

// codeOption reports whether the word a is an option of the interpreter key that gives code.
// attached is true when code holds the code. Else the code is the next word.
func codeOption(key, a string) (code string, attached, ok bool) {
	if a == "--eval" || slices.Contains(inlineCodeOpts[key], a) {
		return "", false, true
	}
	if key == "php" {
		if len(a) > 2 && strings.HasPrefix(a, "-r") {
			return a[2:], true, true
		}
		return "", false, false
	}
	if opt, val, eq := strings.Cut(a, "="); eq && (opt == "--eval" || (opt == "--print" && slices.Contains(inlineCodeOpts[key], opt))) {
		return val, true, true
	}
	if !isShortCluster(a) {
		return "", false, false
	}
	cl := readCluster(key, a)
	return cl.code, cl.code != "", cl.isCode
}

// codeLetters gives the letters of the short options that give code. For Perl, Ruby, and
// Node.js, -c only checks the syntax.
func codeLetters(key string) string {
	switch key {
	case "python":
		return "c"
	case "perl":
		return "eE"
	case "php":
		return ""
	}
	return "e"
}

// optionCluster holds the facts of one word of short options.
type optionCluster struct {
	isCode bool   // a letter gives code
	code   string // the code in the same word, or "" when the code is the next word
	next   bool   // the last letter takes the next word as its value
	edits  bool   // the word has the letter i
}

// readCluster reads the cluster a of the interpreter key from the left, so a letter in a value
// is no option.
func readCluster(key, a string) (cl optionCluster) {
	for i := 1; i < len(a); i++ {
		ch := a[i]
		cl.edits = cl.edits || ch == 'i'
		switch {
		case strings.IndexByte(codeLetters(key), ch) >= 0:
			cl.isCode, cl.code = true, a[i+1:]
			return cl
		case strings.IndexByte(shortValueOpts[key], ch) >= 0:
			cl.next = i+1 == len(a) && slices.Contains(inlineValueOpts[key], "-"+string(ch))
			return cl
		case key == "ruby" && ch == 'K' && i+1 < len(a):
			i++
		case key == "ruby" && ch == 'W' && i+1 < len(a) && a[i+1] >= '0' && a[i+1] <= '9':
			i++
		case !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9'):
			return cl
		}
	}
	return cl
}

// takesNext is true when the option a of the interpreter key takes the next word as its value.
func takesNext(key, a string) bool {
	return slices.Contains(inlineValueOpts[key], a) || (isShortCluster(a) && readCluster(key, a).next)
}

// hereString returns the target word of the first here-string redirect, or "".
func hereString(redirs []string) string {
	for i := 0; i+1 < len(redirs); i += 2 {
		if redirs[i] == "<<<" {
			return redirs[i+1]
		}
	}
	return ""
}
