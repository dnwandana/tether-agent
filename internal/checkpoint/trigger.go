package checkpoint

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/dnwandana/tether-agent/internal/fsutil"
	"github.com/dnwandana/tether-agent/internal/security"
)

// commandRE matches the terminal commands that can change or delete files in the raw text.
// The list is the Hermes list (agent/tool_dispatch_helpers.py _DESTRUCTIVE_PATTERNS). The
// second arm of the trigger tests the same verbs and more on each parsed command.
var commandRE = regexp.MustCompile("(?:^|\\s|&&|\\|\\||;|`)(?:rm\\s|rmdir\\s|cp\\s|install\\s|mv\\s|sed\\s+-i|truncate\\s|dd\\s|shred\\s|git\\s+(?:reset|clean|checkout)\\s)")

// destructive reports whether a terminal command takes a checkpoint. It reads cmd one time.
func destructive(cmd string) bool {
	return destructiveParsed(cmd, security.ReadCommand(cmd))
}

// destructiveParsed is the trigger with two arms, and one hit is sufficient. The first arm
// is the Hermes rule on the raw text: commandRE, or a ">" overwrite. It stays, because the
// reader does not open each form, for example the rm of "find . -exec rm {} +" and the body
// of a here-document. The second arm tests the verbs on each command of p. A command that
// the reader cannot read takes a checkpoint, because a missed checkpoint loses data.
func destructiveParsed(cmd string, p security.Parsed) bool {
	if commandRE.MatchString(cmd) || overwrites(cmd) || !p.Read {
		return true
	}
	return slices.ContainsFunc(p.Cmds, verbHit)
}

// verbHit reports whether one parsed command has a verb that can change or delete files.
// The verbs are the Hermes list and these more: git switch, git restore, git apply, git am,
// git stash, patch, and find -delete.
func verbHit(c security.SimpleCmd) bool {
	if len(c.Argv) == 0 {
		return false
	}
	args := c.Argv[1:]
	switch filepath.Base(c.Argv[0]) {
	case "rm", "rmdir", "cp", "install", "mv", "truncate", "dd", "shred":
		return true
	case "sed":
		for _, a := range args {
			if a == "--in-place" || strings.HasPrefix(a, "--in-place=") {
				return true
			}
			if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "i") {
				return true
			}
		}
	case "git":
		// The subcommand is the first argument that is not an option. -C, -c, and these long
		// options take the next argument as the value when they have no "=".
		for i := 0; i < len(args); i++ {
			a := args[i]
			switch a {
			case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--super-prefix", "--config-env":
				i++
				continue
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
			switch a {
			case "reset", "clean", "checkout", "switch", "restore":
				return true
			case "apply", "am":
				// --apply makes a report option apply the patch too.
				rest := args[i+1:]
				return slices.Contains(rest, "--apply") || !slices.ContainsFunc(rest, func(w string) bool {
					return w == "--check" || w == "--stat" || w == "--numstat"
				})
			case "stash":
				return stashWrites(args[i+1:])
			}
			return false
		}
	case "patch":
		return !slices.Contains(args, "--dry-run")
	case "find":
		return slices.Contains(args, "-delete")
	}
	return false
}

// stashWrites reports whether git stash with the words args can change the files of the
// project. Only list and show only report. A missed checkpoint loses data, so each other
// word counts as a change, also the message word of "git stash -m wip".
func stashWrites(args []string) bool {
	for _, a := range args {
		if a == "-m" || a == "--message" {
			// The next word is the message of a push, not a subcommand.
			return true
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		return a != "list" && a != "show"
	}
	return true
}

// overwrites reports whether cmd has a ">" that overwrites a file. It skips ">>", "N>&M",
// ">&N", and a redirect to /dev/null. Hermes matches these too.
func overwrites(cmd string) bool {
	for i := 0; i < len(cmd); i++ {
		if cmd[i] != '>' {
			continue
		}
		if i+1 < len(cmd) && cmd[i+1] == '>' {
			i++
			continue
		}
		if i+1 < len(cmd) && cmd[i+1] == '&' {
			continue
		}
		rest := strings.TrimLeft(cmd[i+1:], " \t")
		if rest == "" {
			continue
		}
		if strings.HasPrefix(rest, "/dev/null") {
			after := rest[len("/dev/null"):]
			if after == "" || strings.ContainsRune(" \t;&|)", rune(after[0])) {
				continue
			}
		}
		return true
	}
	return false
}

// Targets returns the start folders of a tool call that takes a checkpoint, as clean absolute
// paths, the base folder first and with no duplicates. It returns nil for a call that is no
// trigger. workDir is the working folder of the session. paths holds the resolved paths of a
// write_file or patch call.
//
// For a terminal command, destructiveParsed is the trigger, and the same parse finds the folders. A
// cd of the main shell moves the folder of the parts after it. A cd that can run outside the
// main shell moves nothing. A pushd saves the folder, and a popd goes back to it.
//
// For a command that the parser cannot read, a leading "cd <dir> &&" or "cd <dir>;" moves the
// base folder. The targets are then the base folder and the folder of each absolute path word
// after the cd.
func Targets(tool string, args json.RawMessage, workDir string, paths []string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	switch tool {
	case "write_file", "patch":
		for _, p := range paths {
			if filepath.IsAbs(p) {
				add(filepath.Dir(filepath.Clean(p)))
			}
		}
		return out
	case "terminal":
		var a struct {
			Command    string `json:"command"`
			Workdir    string `json:"workdir"`
			Background bool   `json:"background"`
		}
		if json.Unmarshal(args, &a) != nil || a.Background {
			return nil
		}
		parsed := security.ReadCommand(a.Command)
		if !destructiveParsed(a.Command, parsed) {
			return nil
		}
		base := ""
		if workDir != "" {
			base = filepath.Clean(workDir)
		}
		if a.Workdir != "" {
			base = absFrom(workDir, a.Workdir)
		}
		if !parsed.Read {
			// A missed checkpoint loses data, so the command still takes one.
			rest := a.Command
			if dir, after, ok := leadingCD(a.Command); ok {
				base, rest = absFrom(base, dir), after
			}
			add(base)
			for f := range strings.FieldsSeq(rest) {
				if i := strings.LastIndexByte(f, '>'); i >= 0 {
					f = f[i+1:]
				}
				add(wordFolder(f))
			}
			return out
		}
		cwd := base
		// stack holds the folders that pushd saved, the newest last.
		var stack []string
		for _, c := range parsed.Cmds {
			if len(c.Argv) == 0 {
				continue
			}
			if c.Depth == 0 && !parsed.CdOutsideMain {
				switch filepath.Base(c.Argv[0]) {
				case "popd":
					// The terminal tool starts a new shell, so the stack starts empty. A popd
					// with an empty stack fails and keeps the folder. A popd with an argument
					// makes the folder unknown, so the later parts add only their absolute
					// paths.
					switch {
					case len(c.Argv) > 1:
						cwd = ""
					case len(stack) > 0:
						cwd, stack = stack[len(stack)-1], stack[:len(stack)-1]
					}
					continue
				case "cd", "pushd":
					next, ok := moveDir(cwd, c.Argv[1:])
					if !ok {
						return nil
					}
					if filepath.Base(c.Argv[0]) == "pushd" {
						stack = append(stack, cwd)
					}
					cwd = next
					continue
				}
			}
			add(cwd)
			for _, w := range c.Argv {
				add(wordFolder(w))
			}
			for i := 0; i+1 < len(c.Redirs); i += 2 {
				if security.RedirectWrites(c.Redirs[i : i+2]) {
					add(wordFolder(c.Redirs[i+1]))
				}
			}
		}
		return out
	}
	return nil
}

// leadingCD reads a leading "cd <dir> &&" or "cd <dir>;" from the text of cmd. ok is false
// when cmd does not start with such a cd, or when the word of the cd is not literal.
func leadingCD(cmd string) (dir, rest string, ok bool) {
	s := strings.TrimLeft(cmd, " \t")
	if !strings.HasPrefix(s, "cd") || len(s) < 3 || (s[2] != ' ' && s[2] != '\t') {
		return "", "", false
	}
	s = strings.TrimLeft(s[2:], " \t")
	if s == "" {
		return "", "", false
	}
	if q := s[0]; q == '"' || q == '\'' {
		end := strings.IndexByte(s[1:], q)
		if end < 0 {
			return "", "", false
		}
		dir = s[1 : 1+end]
		if q == '"' && strings.ContainsAny(dir, "$`\\") {
			return "", "", false
		}
		s = s[end+2:]
	} else {
		end := strings.IndexAny(s, " \t;&")
		if end < 0 {
			end = len(s)
		}
		dir = s[:end]
		if strings.ContainsAny(dir, "$`\\*?({") {
			return "", "", false
		}
		s = s[end:]
	}
	if dir == "" || dir == "-" {
		return "", "", false
	}
	s = strings.TrimLeft(s, " \t")
	switch {
	case strings.HasPrefix(s, "&&"):
		return dir, s[2:], true
	case strings.HasPrefix(s, ";"):
		return dir, s[1:], true
	}
	return "", "", false
}

// moveDir returns the folder after a cd or pushd with the arguments args. ok is false when
// the folder is not known.
func moveDir(cwd string, args []string) (string, bool) {
	args = append([]string(nil), args...)
	for i, a := range args {
		if a == "~" || strings.HasPrefix(a, "~/") {
			if args[i] = absFrom("", a); args[i] == "" {
				return cwd, false
			}
		}
	}
	return security.MoveDir(cwd, cwd != "" || firstIsAbs(args), args)
}

// firstIsAbs reports whether the first word of args that is no option is an absolute path.
func firstIsAbs(args []string) bool {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			return filepath.IsAbs(a)
		}
	}
	return false
}

// absFrom returns p as a clean absolute path. "~" and "~/" use the home folder. A relative
// p starts at base. It returns "" when p is relative and base is "".
func absFrom(base, p string) string {
	switch {
	case p == "~" || strings.HasPrefix(p, "~/"):
		if p = fsutil.ExpandHome(p); !filepath.IsAbs(p) {
			return ""
		}
		return p
	case filepath.IsAbs(p):
		return filepath.Clean(p)
	case base == "" || !filepath.IsAbs(base):
		return ""
	}
	return filepath.Join(base, p)
}

// wordFolder returns the folder of one word of a command when the word is an absolute path
// that a checkpoint can use. It returns "" for any other word.
func wordFolder(f string) string {
	if len(f) >= 2 && (f[0] == '\'' || f[0] == '"') && f[len(f)-1] == f[0] {
		f = f[1 : len(f)-1]
	}
	if strings.HasPrefix(f, "-") && strings.Contains(f, "=") {
		f = f[strings.IndexByte(f, '=')+1:]
	}
	if !strings.HasPrefix(f, "/") && !strings.HasPrefix(f, "~/") {
		return ""
	}
	if strings.ContainsAny(f, "$`*?") {
		return ""
	}
	if f == "/dev/null" || strings.HasPrefix(f, "/dev/") || strings.HasPrefix(f, "/proc/") {
		return ""
	}
	abs := absFrom("", f)
	if abs == "" {
		return ""
	}
	if strings.HasSuffix(f, "/") {
		return abs
	}
	return filepath.Dir(abs)
}
