package tools

import (
	"encoding/json"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/dnwandana/tether-agent/internal/security"
)

// maxOutsideHosts is the number of hosts that the set keeps.
const maxOutsideHosts = 20

// OutsideFacts are the facts of a run that read outside content: the sources, the hosts of
// the sources, and a count of each tool call. They hold no content.
type OutsideFacts struct {
	Sources, Hosts []string
	ToolCounts     map[string]int
}

// outsideSet is the Outside field of TurnState. TurnState.mu guards it. The maps are made on
// the first write.
type outsideSet struct {
	sources, hosts map[string]bool
	counts         map[string]int
}

// outsideInit makes the maps of the set when they do not exist. The caller holds t.mu.
func (t *TurnState) outsideInit() *outsideSet {
	s := &t.Outside
	if s.sources == nil {
		s.sources = map[string]bool{}
		s.hosts = map[string]bool{}
		s.counts = map[string]int{}
	}
	return s
}

func (s *outsideSet) addHost(host string) {
	h := validHost(host)
	if h == "" {
		return
	}
	if s.hosts[h] || len(s.hosts) < maxOutsideHosts {
		s.hosts[h] = true
	}
}

// validHost returns the lower-case host, or "" when it is not 1 to 253 characters of [a-z0-9.-].
func validHost(h string) string {
	h = strings.ToLower(h)
	if h == "" || len(h) > 253 {
		return ""
	}
	for _, r := range h {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '.' && r != '-' {
			return ""
		}
	}
	return h
}

// MarkOutside adds source, and host when it is valid, to the outside set of the run. An
// empty source does nothing. It also sets the outside flag of the script when env has one.
func MarkOutside(env *Env, source, host string) {
	if env == nil || source == "" {
		return
	}
	if env.ScriptOutside != nil {
		env.ScriptOutside.Store(true)
	}
	t := env.turn()
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.outsideInit()
	s.sources[source] = true
	s.addHost(host)
}

// Outside returns a copy of the outside facts of the run. A nil env gives the zero value.
func Outside(env *Env) OutsideFacts {
	if env == nil {
		return OutsideFacts{}
	}
	t := env.turn()
	t.mu.Lock()
	defer t.mu.Unlock()
	s := &t.Outside
	var f OutsideFacts
	for k := range s.sources {
		f.Sources = append(f.Sources, k)
	}
	for k := range s.hosts {
		f.Hosts = append(f.Hosts, k)
	}
	sort.Strings(f.Sources)
	sort.Strings(f.Hosts)
	if len(s.counts) > 0 {
		f.ToolCounts = make(map[string]int, len(s.counts))
		maps.Copy(f.ToolCounts, s.counts)
	}
	return f
}

// AddOutside adds each source, host, and count of f to the outside set of the run.
func AddOutside(env *Env, f OutsideFacts) {
	if env == nil || (len(f.Sources) == 0 && len(f.Hosts) == 0 && len(f.ToolCounts) == 0) {
		return
	}
	t := env.turn()
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.outsideInit()
	for _, k := range f.Sources {
		if k != "" {
			s.sources[k] = true
		}
	}
	for _, h := range f.Hosts {
		s.addHost(h)
	}
	for k, v := range f.ToolCounts {
		s.counts[k] += v
	}
}

// IsOutsideTool reports whether the tool returns text from outside the machine. The built-in
// tools take the answer from the Outside field of their row. Each MCP tool is outside.
func IsOutsideTool(name string) bool {
	return builtinSpecs[name].Outside || strings.HasPrefix(name, MCPPrefix)
}

// countTool adds one to the call count of the tool.
func countTool(env *Env, name string) {
	if env == nil {
		return
	}
	t := env.turn()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.outsideInit().counts[name]++
}

// noteOutside marks the run after a call of an outside tool. A terminal call marks the run
// only when it had no error, and when a part of the command is a network program or reads a
// spill file of outside text. These reads of a spill file mark nothing: a path in inline code,
// for example in "python3 -c", a path with another variable, a substitution, or a brace
// expansion, a read of the whole folder, for example with "grep -r", and a glob whose files
// the command deleted. web_fetch marks the host of each URL of urls. browser_navigate marks the host of url.
func noteOutside(name string, t Tool, args json.RawMessage, env *Env, runErr error) {
	switch {
	case name == "terminal":
		if runErr != nil {
			return
		}
		var a struct {
			Command string `json:"command"`
			Workdir string `json:"workdir"`
		}
		if json.Unmarshal(args, &a) != nil {
			return
		}
		cmds := security.ReadCommand(a.Command).Cmds
		markSpillReads(env, cmds, a.Workdir)
		for _, c := range cmds {
			if prog, host, ok := security.IsNetworkProgram(c); ok {
				MarkOutside(env, "terminal:"+prog, host)
			}
		}
	case name == "browser_navigate":
		var a struct {
			URL string `json:"url"`
		}
		host := ""
		if json.Unmarshal(args, &a) == nil {
			if u, err := url.Parse(a.URL); err == nil {
				host = u.Hostname()
			}
		}
		MarkOutside(env, name, host)
	case name == "web_fetch":
		var a struct {
			URLs []string `json:"urls"`
		}
		if json.Unmarshal(args, &a) != nil || len(a.URLs) == 0 {
			MarkOutside(env, name, "")
			return
		}
		for _, raw := range a.URLs {
			host := ""
			if u, err := url.Parse(raw); err == nil {
				host = u.Hostname()
			}
			MarkOutside(env, name, host)
		}
	case strings.HasPrefix(name, MCPPrefix):
		MarkOutside(env, name, strings.TrimPrefix(t.Toolset(), MCPPrefix))
	case IsOutsideTool(name):
		MarkOutside(env, name, "")
	}
}

// maxSpillGlobs is the number of different globs of the spill folder that one command can have.
// One more glob counts as a read of each file of the folder, so the work stays small.
const maxSpillGlobs = 32

// spillVarRE finds a leading $HOME or $TETHER_HOME of a word, also in braces and with a default.
var spillVarRE = regexp.MustCompile(`^\$(?:(HOME|TETHER_HOME)\b|\{(HOME|TETHER_HOME)(?::?-[^}]*)?\})`)

// expandSpillVar returns word with the value of a leading $HOME or $TETHER_HOME. The value of
// $TETHER_HOME is the data dir.
func expandSpillVar(env *Env, word string) string {
	m := spillVarRE.FindStringSubmatch(word)
	switch {
	case m == nil:
		return word
	case m[1]+m[2] == "HOME":
		return expandHome("~") + word[len(m[0]):]
	default:
		return env.DataDir + word[len(m[0]):]
	}
}

// spillGlobs marks the run for the globs of one command that match files of the spill folder.
type spillGlobs struct {
	env  *Env
	dir  string
	seen map[string]bool
	// names holds the files of outside text in dir. listed is true after the read of dir.
	names  []string
	listed bool
}

// mark marks the source of each spill file of outside text that the absolute glob path
// matches. It reads the folder one time for a command, and only for a glob of the folder.
func (s *spillGlobs) mark(path string) {
	// The shell also accepts "[!" for a class that does not match. filepath.Match has only "[^".
	folder, base := filepath.Split(strings.ReplaceAll(path, "[!", "[^"))
	if ok, _ := filepath.Match(filepath.Clean(folder), s.dir); !ok && filepath.Dir(path) != s.dir {
		return
	}
	if s.seen[base] || len(s.seen) > maxSpillGlobs {
		return
	}
	s.seen[base] = true
	if len(s.seen) > maxSpillGlobs {
		base = "*"
	}
	if !s.listed {
		s.listed = true
		// A folder that does not exist has no files.
		files, _ := os.ReadDir(s.dir)
		for _, f := range files {
			if outsideSpillSource(s.env, filepath.Join(s.dir, f.Name())) != "" {
				s.names = append(s.names, f.Name())
			}
		}
	}
	for _, name := range s.names {
		if ok, _ := filepath.Match(base, name); ok {
			MarkOutside(s.env, outsideSpillSource(s.env, filepath.Join(s.dir, name)), "")
		}
	}
}

// markSpillReads marks the run for each argument and input redirect of a part that names a
// spill file of outside text. The source is the source of the file, as for read_file, so the
// memory hold counts it. A word names a file by its path, by a path after a leading $HOME or
// $TETHER_HOME, by a glob, or by the path after "=", for example in "if=<path>" and
// "--file=<path>". A path is resolved from the workdir of the call and from the folder of the
// last cd, because a cd in a subshell does not move the main shell.
func markSpillReads(env *Env, cmds []security.SimpleCmd, workdir string) {
	if env == nil || env.DataDir == "" {
		return
	}
	start := resolvePath(env, workdir)
	dir := start
	globs := &spillGlobs{env: env, dir: filepath.Join(env.DataDir, "cache", "spill"), seen: map[string]bool{}}
	markPath := func(word string) {
		word = expandSpillVar(env, word)
		glob := strings.ContainsAny(word, "*?[")
		if !glob && !spillNameRE.MatchString(filepath.Base(word)) {
			return
		}
		for _, from := range []string{start, dir} {
			path := resolvePath(&Env{WorkDir: from}, word)
			if glob {
				globs.mark(path)
			} else {
				MarkOutside(env, outsideSpillSource(env, path), "")
			}
		}
	}
	mark := func(word string) {
		markPath(word)
		if _, path, ok := strings.Cut(word, "="); ok {
			markPath(path)
		}
	}
	for _, c := range cmds {
		if len(c.Argv) == 0 {
			continue
		}
		if c.Argv[0] == "cd" {
			for _, w := range c.Argv[1:] {
				if strings.HasPrefix(w, "-") {
					continue
				}
				// Another word that the shell expands names no known folder.
				if w = expandSpillVar(env, w); !strings.ContainsAny(w, "$`*?[") {
					dir = resolvePath(&Env{WorkDir: dir}, w)
				}
				break
			}
			continue
		}
		for _, w := range c.Argv {
			mark(w)
		}
		for i := 0; i+1 < len(c.Redirs); i += 2 {
			if strings.TrimLeft(c.Redirs[i], "0123456789") == "<" {
				mark(c.Redirs[i+1])
			}
		}
	}
}
