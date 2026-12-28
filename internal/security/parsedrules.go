package security

import (
	"regexp"
	"slices"
	"strings"
)

// parsedRules returns the rules that need the parsed command and whose ID is not in have. The
// fetch rule of a download that the command runs comes first. The rule of a ps that shows the
// environment of the processes comes next. A script rule stays last, so each other rule decides
// the text of the card and the grant. It returns nil for a command that the gate cannot read.
func parsedRules(p Parsed, have []Pattern) []Pattern {
	if !p.Read {
		return nil
	}
	var out []Pattern
	has := func(id string) bool {
		return slices.ContainsFunc(have, func(pat Pattern) bool { return pat.ID == id })
	}
	add := func(id string) {
		if has(id) {
			return
		}
		if pat, ok := PatternByID(id); ok {
			out = append(out, pat)
		}
	}
	if !has("pipe_remote_content_to_shell") && (pipesDownload(p) || runsDownload(p)) {
		add("pipe_remote_content_to_shell")
	}
	if slices.ContainsFunc(p.Cmds, func(c SimpleCmd) bool { return psShowsEnv(c, p) }) {
		add("read_process_environment")
	}
	// The reader sets inner for the shell part of a "-c" string, in each spelling of the
	// options.
	if slices.ContainsFunc(p.Cmds, func(c SimpleCmd) bool { return c.inner > 0 && chatShells[partName(c)] }) {
		add("shell_command_via_c_lc_flag")
	}
	// The rule of a here-document names the same inline code.
	if runsInline(p) && !has("script_execution_via_heredoc") {
		add("script_execution_via_e_c_flag")
	}
	return out
}

// psLongValues holds the long options of ps that take the next word when they have no "=".
var psLongValues = []string{
	"--cols", "--columns", "--format", "--group", "--Group", "--lines", "--pid", "--ppid",
	"--quick-pid", "--rows", "--sid", "--sort", "--tty", "--user", "--User", "--width",
}

// psOptionWord finds a word with no dash that ps reads as BSD options. Each other word with
// no dash is an operand.
var psOptionWord = regexp.MustCompile(`^[acefghjklmnopqrstuvwxEHLMNOSTUVXZ]+$`)

// psShowsEnv reports whether c is a ps command that also shows the environment of the
// processes: the BSD option e, or the option -E of macOS.
func psShowsEnv(c SimpleCmd, p Parsed) bool {
	if !plainProgram(c, p) || progBase(c) != "ps" {
		return false
	}
	args := c.Argv[1:]
	for i := 0; i < len(args); i++ {
		a := args[i]
		// env holds the letters that show the environment, and values the letters that take a
		// value.
		letters, env, values := a, "eE", "oOkpqtU"
		switch {
		case strings.HasPrefix(a, "--"):
			if slices.Contains(psLongValues, a) {
				i++
			}
			continue
		case strings.HasPrefix(a, "-"):
			// With a dash, e selects each process.
			letters, env, values = a[1:], "E", "CGOUgkopqstu"
		case !psOptionWord.MatchString(a):
			continue
		}
		for j := 0; j < len(letters); j++ {
			if strings.IndexByte(env, letters[j]) >= 0 {
				return true
			}
			// The value is the rest of the word, or the next word when the rest is empty.
			if strings.IndexByte(values, letters[j]) >= 0 {
				if j == len(letters)-1 {
					i++
				}
				break
			}
		}
	}
	return false
}

// pipesDownload reports whether a part of p runs its standard input behind a curl or wget part
// of the same pipeline.
func pipesDownload(p Parsed) bool {
	first := map[int]int{} // the first place of a curl or wget part, for each pipeline
	for _, c := range p.Cmds {
		if name := partName(c); c.pipeline == 0 || (name != "curl" && name != "wget") {
			continue
		}
		if at, ok := first[c.pipeline]; !ok || c.pipeAt < at {
			first[c.pipeline] = c.pipeAt
		}
	}
	if len(first) == 0 {
		return false
	}
	for i, c := range p.Cmds {
		if at, ok := first[c.pipeline]; ok && c.pipeAt > at && runsStdin(p, i) {
			return true
		}
	}
	return false
}

// runsDownload reports whether a part of p runs a file that a curl or wget part of p writes.
func runsDownload(p Parsed) bool {
	p.Cmds = resolveVars(p)
	var files []string
	for i, c := range p.Cmds {
		// "sudo curl u > f" keeps the redirect at sudo.
		c.Redirs = statementRedirs(p, i)
		files = append(files, fetchedFiles(c)...)
	}
	if len(files) == 0 {
		return false
	}
	ran := ranFiles(p)
	return slices.ContainsFunc(files, func(file string) bool {
		ok, _ := ran.runs(file)
		return ok
	})
}

// fetchedFiles returns the files that a curl or wget part writes. It returns nil for each other
// program.
func fetchedFiles(c SimpleCmd) []string {
	name := partName(c)
	letter, long := byte('o'), "--output"
	switch name {
	case "curl":
	case "wget":
		letter, long = 'O', "--output-document"
	default:
		return nil
	}
	opt := urlFileOpts[name]
	short := opt.files + opt.folders + opt.values // the short options that take a value
	longValue := slices.Concat(opt.long, opt.folder)
	// wget writes to the remote name when it has no output option. curl needs an option.
	remote := name == "wget"
	named := false // the part has an output option
	var files, operands []string
	args := c.Argv[1:]
	i := 0
	next := func() string {
		if i+1 >= len(args) {
			return ""
		}
		i++
		return args[i]
	}
	for ; i < len(args); i++ {
		switch a := args[i]; {
		case strings.HasPrefix(a, "--"):
			_, val, eq := strings.Cut(a, "=")
			if name == "curl" && longOptIs(a, []string{"--remote-name-all"}) {
				remote = true
				continue
			}
			if !eq && longOptIs(a, longValue) {
				val = next()
			}
			if longOptIs(a, []string{long}) {
				named = true
				files = append(files, val)
			}
		case isShortCluster(a):
			for j := 1; j < len(a); j++ {
				if name == "curl" && a[j] == 'O' {
					remote = true
				}
				if strings.IndexByte(short, a[j]) < 0 {
					continue
				}
				// The option takes the rest of the word, or the next word.
				val := a[j+1:]
				if val == "" {
					val = next()
				}
				if a[j] == letter {
					named = true
					files = append(files, val)
				}
				break
			}
		default:
			operands = append(operands, a)
		}
	}
	if remote && !named {
		for _, u := range operands {
			if end := strings.IndexAny(u, "?#"); end >= 0 {
				u = u[:end]
			}
			files = append(files, u[strings.LastIndex(u, "/")+1:])
		}
	}
	for j := 0; j+1 < len(c.Redirs); j += 2 {
		if RedirectWrites(c.Redirs[j : j+2]) {
			files = append(files, c.Redirs[j+1])
		}
	}
	return slices.DeleteFunc(files, func(f string) bool { return f == "" || f == "-" })
}
