package checkpoint

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// commandRE matches the terminal commands that can change or delete files. The list is the
// Hermes list (agent/tool_dispatch_helpers.py _DESTRUCTIVE_PATTERNS).
var commandRE = regexp.MustCompile("(?:^|\\s|&&|\\|\\||;|`)(?:rm\\s|rmdir\\s|cp\\s|install\\s|mv\\s|sed\\s+-i|truncate\\s|dd\\s|shred\\s|git\\s+(?:reset|clean|checkout)\\s)")

// laterCDRE matches a cd in the rest of a command, after the leading cd. The parser cannot
// follow it.
var laterCDRE = regexp.MustCompile(`(?:^|&&|\|\||;|\|)\s*cd(?:\s|$)`)

// destructive reports whether cmd matches commandRE or overwrites a file with ">".
func destructive(cmd string) bool {
	return commandRE.MatchString(cmd) || overwrites(cmd)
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
// trigger and for a terminal command that the parser cannot read. workDir is the working
// folder of the session.
func Targets(tool string, args json.RawMessage, workDir string) []string {
	switch tool {
	case "write_file", "patch":
		var a struct {
			Path string `json:"path"`
		}
		if json.Unmarshal(args, &a) != nil || a.Path == "" {
			return nil
		}
		abs := absFrom(workDir, a.Path)
		if abs == "" {
			return nil
		}
		return []string{filepath.Dir(abs)}
	case "terminal":
		var a struct {
			Command    string `json:"command"`
			Workdir    string `json:"workdir"`
			Background bool   `json:"background"`
		}
		if json.Unmarshal(args, &a) != nil || a.Background || !destructive(a.Command) {
			return nil
		}
		base := ""
		if workDir != "" {
			base = filepath.Clean(workDir)
		}
		if a.Workdir != "" {
			base = absFrom(workDir, a.Workdir)
		}
		rest := a.Command
		dir, after, found, ok := leadingCD(a.Command)
		if !ok {
			return nil
		}
		if found {
			base = absFrom(base, dir)
			rest = after
		}
		if laterCDRE.MatchString(rest) {
			return nil
		}
		var out []string
		seen := map[string]bool{}
		add := func(p string) {
			if p != "" && !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
		add(base)
		for _, p := range pathArgs(rest) {
			add(p)
		}
		return out
	}
	return nil
}

// leadingCD reads a leading "cd <dir> &&" or "cd <dir>;". found is false when cmd does not
// start with cd. ok is false when it starts with a cd that the parser cannot read.
func leadingCD(cmd string) (dir, rest string, found, ok bool) {
	s := strings.TrimLeft(cmd, " \t")
	if !strings.HasPrefix(s, "cd") || len(s) < 3 || (s[2] != ' ' && s[2] != '\t') {
		return "", "", false, true
	}
	s = strings.TrimLeft(s[2:], " \t")
	if s == "" {
		return "", "", true, false
	}
	var word string
	if q := s[0]; q == '"' || q == '\'' {
		end := strings.IndexByte(s[1:], q)
		if end < 0 {
			return "", "", true, false
		}
		word = s[1 : 1+end]
		if q == '"' && strings.ContainsAny(word, "$`\\") {
			return "", "", true, false
		}
		s = s[end+2:]
	} else {
		end := strings.IndexAny(s, " \t;&")
		if end < 0 {
			end = len(s)
		}
		word = s[:end]
		if strings.ContainsAny(word, "$`\\*?({") {
			return "", "", true, false
		}
		s = s[end:]
	}
	if word == "" || word == "-" {
		return "", "", true, false
	}
	s = strings.TrimLeft(s, " \t")
	switch {
	case strings.HasPrefix(s, "&&"):
		return word, s[2:], true, true
	case strings.HasPrefix(s, ";"):
		return word, s[1:], true, true
	}
	return "", "", true, false
}

// absFrom returns p as a clean absolute path. "~" and "~/" use the home folder. A relative
// p starts at base. It returns "" when p is relative and base is "".
func absFrom(base, p string) string {
	switch {
	case p == "~" || strings.HasPrefix(p, "~/"):
		home := os.Getenv("HOME")
		if home == "" {
			return ""
		}
		return filepath.Join(home, p[1:])
	case filepath.IsAbs(p):
		return filepath.Clean(p)
	case base == "" || !filepath.IsAbs(base):
		return ""
	}
	return filepath.Join(base, p)
}

// pathArgs returns the folder of each absolute path argument of cmd.
func pathArgs(cmd string) []string {
	var out []string
	for f := range strings.FieldsSeq(cmd) {
		if len(f) >= 2 && (f[0] == '\'' || f[0] == '"') && f[len(f)-1] == f[0] {
			f = f[1 : len(f)-1]
		}
		if i := strings.LastIndexByte(f, '>'); i >= 0 {
			f = f[i+1:]
		}
		if strings.HasPrefix(f, "-") && strings.Contains(f, "=") {
			f = f[strings.IndexByte(f, '=')+1:]
		}
		if !strings.HasPrefix(f, "/") && !strings.HasPrefix(f, "~/") {
			continue
		}
		if strings.ContainsAny(f, "$`*?") {
			continue
		}
		if f == "/dev/null" || strings.HasPrefix(f, "/dev/") || strings.HasPrefix(f, "/proc/") {
			continue
		}
		abs := absFrom("", f)
		if abs == "" {
			continue
		}
		if strings.HasSuffix(f, "/") {
			out = append(out, abs)
		} else {
			out = append(out, filepath.Dir(abs))
		}
	}
	return out
}
