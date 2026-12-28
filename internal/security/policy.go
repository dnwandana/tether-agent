package security

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// Policy holds the settings that the gate reads on each decision. A caller sets the whole
// policy with SetPolicy, or one field with UpdatePolicy.
type Policy struct {
	// HumanOnly is the raise list: the entries of approvals.human_only.
	HumanOnly []string
	// ProtectedPaths are the paths that a shell write must not change. See compileProtected.
	ProtectedPaths []string
	// BoundSecrets are the names of exec_secrets.
	BoundSecrets []string
}

// policyState is the compiled form of a Policy. It never changes after SetPolicy stores it,
// so a reader sees one whole state.
type policyState struct {
	raw            Policy
	humanOnly      map[string]bool
	protected      []Pattern
	protectedLower []string
	bound          map[string]string // the upper-case name to its original form
	dataDir        string            // the folder of the state.db entry, or ""
	home           string            // the home folder of the process, or ""
	mentions       []mentionRule     // the mention rules of a script, in policy order
}

var (
	policyPtr   atomic.Pointer[policyState]
	policyMu    sync.Mutex // serializes UpdatePolicy
	emptyPolicy = &policyState{}
)

// currentPolicy returns the stored state. A nil pointer reads as the empty policy.
func currentPolicy() *policyState {
	if st := policyPtr.Load(); st != nil {
		return st
	}
	return emptyPolicy
}

// SetPolicy compiles the three fields of p one time and stores the result. It replaces the
// whole policy: a field that p does not name becomes empty.
func SetPolicy(p Policy) {
	policyMu.Lock()
	defer policyMu.Unlock()
	setPolicyLocked(p)
}

func setPolicyLocked(p Policy) {
	st := &policyState{
		raw: Policy{
			HumanOnly:      append([]string(nil), p.HumanOnly...),
			ProtectedPaths: append([]string(nil), p.ProtectedPaths...),
			BoundSecrets:   append([]string(nil), p.BoundSecrets...),
		},
		humanOnly: make(map[string]bool, len(p.HumanOnly)),
		bound:     make(map[string]string, len(p.BoundSecrets)),
	}
	for _, e := range p.HumanOnly {
		st.humanOnly[e] = true
	}
	for _, n := range p.BoundSecrets {
		st.bound[strings.ToUpper(n)] = n
	}
	for _, e := range p.ProtectedPaths {
		if b := strings.TrimSuffix(e, "/"); e != "" && filepath.Base(b) == "state.db" {
			st.dataDir = absClean(filepath.Dir(b))
			break
		}
	}
	st.protected, st.protectedLower = compileProtected(p.ProtectedPaths, st.dataDir)
	st.home, _ = os.UserHomeDir()
	st.mentions = compileMentions(p.ProtectedPaths, st)
	policyPtr.Store(st)
}

// UpdatePolicy calls fn on a copy of the current policy and stores the result. A field that
// fn does not change stays as it was.
func UpdatePolicy(fn func(*Policy)) {
	policyMu.Lock()
	defer policyMu.Unlock()
	p := currentPolicy().raw
	fn(&p)
	setPolicyLocked(p)
}

// ResetPolicy sets the empty policy. Tests call it to clear the global state.
func ResetPolicy() { SetPolicy(Policy{}) }

// compileProtected builds the dangerous rules for shell writes to the protected paths, and the
// lower-case paths for the second form of a command. A path that ends in "/" is a folder and
// covers all files in it. A file path also covers the names that start with it, for example
// state.db-wal. A path in the home folder also matches the "~", "$HOME", and "${HOME}" forms.
// A state.db path also gets a use rule that matches each command that names it. The snapshots
// folder of the data dir also gets a use rule. The .env file of dataDir also gets a read rule,
// after its write rule. With an empty dataDir, no read rule exists.
func compileProtected(paths []string, dataDir string) ([]Pattern, []string) {
	home, _ := os.UserHomeDir()
	out := make([]Pattern, 0, len(paths))
	var lower []string
	for _, p := range paths {
		if p == "" {
			continue
		}
		dir := strings.HasSuffix(p, "/")
		base := strings.TrimSuffix(p, "/")
		forms := []string{base}
		if home != "" && home != "/" && strings.HasPrefix(base, home+"/") {
			rest := strings.TrimPrefix(base, home)
			forms = append(forms, "~"+rest, "$home"+rest, "${home}"+rest)
		}
		alts := make([]string, len(forms))
		for i, f := range forms {
			alts[i] = regexp.QuoteMeta(strings.ToLower(f))
			if dir {
				lower = append(lower, strings.ToLower(f)+"/")
			} else {
				lower = append(lower, strings.ToLower(f))
			}
		}
		src := protectedOps + `(?:` + strings.Join(alts, "|") + `)`
		if dir {
			src += "(?:/|[\\s\"'`;&|)]|$)"
		}
		slug := protectedSlug(p)
		if dir && filepath.Base(base) == snapshotsDir {
			out = append(out, newPattern("protected_path_use_"+slug, "use of a copy of the Tether Agent database",
				"(?:"+strings.Join(alts, "|")+")(?:/|[\\s\"'`;&|)]|$)"))
		}
		if filepath.Base(base) == "state.db" {
			out = append(out, newPattern("protected_path_use_"+slug, "use of the Tether Agent database", "(?:"+strings.Join(alts, "|")+")"))
		}
		out = append(out, newPattern("protected_path_write_"+slug, "write to protected path "+p, src))
		if !dir && dataDir != "" && absClean(p) == filepath.Join(dataDir, ".env") {
			// The regex matches no text. Only the target rule finds a read, because a read
			// depends on the program.
			out = append(out, newPattern("protected_path_read_"+slug,
				"read of the secrets file "+p+" in the shell; read_file shows the names with masked values", `[^\s\S]`))
		}
	}
	return out, lower
}

// protectedSlug returns the slug of a protected path for a rule ID.
func protectedSlug(path string) string {
	return strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(strings.TrimSuffix(path, "/")), "_"), "_")
}

// mentionRule is the compiled mention rule of one protected entry.
type mentionRule struct {
	result Pattern        // the rule that mentionHits returns for a match
	dir    bool           // the entry is a folder
	static *regexp.Regexp // the forms 1 to 4
	script *regexp.Regexp // the forms 1 to 4 and the script folder form
	rel    string         // the path of the entry relative to the data dir, or ""
	base   string         // the path of the entry with no final "/"
}

// IsMentionPatternID reports whether id is the ID of a mention rule of a script.
func IsMentionPatternID(id string) bool {
	return strings.HasPrefix(id, "protected_path_mention_")
}

// mentionBefore and the two mentionAfter texts are the path boundary of a mention form. A
// letter, a digit, "_", ".", or "-" next to a form means that the form is part of another
// name. A file entry also does not end before a "/".
const (
	mentionBefore    = `(?:^|[^a-z0-9_.\-])`
	mentionAfterFile = `(?:$|[^a-z0-9_.\-/])`
	mentionAfterDir  = `(?:$|[^a-z0-9_.\-])`
)

// mentionRegexp returns the regexp that matches one of forms at a path boundary.
func mentionRegexp(forms []string, dir bool) *regexp.Regexp {
	alts := make([]string, len(forms))
	for i, f := range forms {
		alts[i] = regexp.QuoteMeta(f)
	}
	after := mentionAfterFile
	if dir {
		after = mentionAfterDir
	}
	return regexp.MustCompile(`(?s)` + mentionBefore + `(?:` + strings.Join(alts, "|") + `)` + after)
}

// compileMentions builds one mention rule for each protected path, in policy order. A rule
// finds a script that names the path in one of five forms, where base is the path with no
// final "/". The forms are matched in lower case, at a path boundary.
//
//  1. base.
//  2. "~", "$HOME", or "${HOME}" and the rest of base, when base is under the home folder.
//  3. The rest of base with no first "/", when base is under the home folder.
//  4. The base name of the data dir, a "/", and the path relative to the data dir.
//  5. The path relative to a folder: "../../" and the path relative to the data dir for the
//     folder of an execute_code script, or the path relative to each folder that the caller
//     gives. Forms 4 and 5 apply to a path under the data dir.
//
// A path with a use rule (the file state.db and the folder snapshots) gets no second rule ID:
// a match returns its use rule. These rules are advice for the owner. A script can build a
// path at run time, so no rule on the text is a control.
func compileMentions(paths []string, st *policyState) []mentionRule {
	var out []mentionRule
	for _, p := range paths {
		if p == "" {
			continue
		}
		dir := strings.HasSuffix(p, "/")
		base := strings.TrimSuffix(p, "/")
		forms := []string{strings.ToLower(base)}
		if st.home != "" && st.home != "/" && strings.HasPrefix(base, st.home+"/") {
			rest := strings.ToLower(strings.TrimPrefix(base, st.home))
			forms = append(forms, "~"+rest, "$home"+rest, "${home}"+rest, strings.TrimPrefix(rest, "/"))
		}
		var rel string
		if st.dataDir != "" && strings.HasPrefix(base, st.dataDir+"/") {
			rel = strings.ToLower(strings.TrimPrefix(base, st.dataDir+"/"))
			forms = append(forms, strings.ToLower(filepath.Base(st.dataDir))+"/"+rel)
		}
		slug := protectedSlug(p)
		result := Pattern{ID: "protected_path_mention_" + slug, Description: "the script names the protected path " + p}
		for _, use := range st.protected {
			if use.ID == "protected_path_use_"+slug && ((filepath.Base(base) == "state.db") || (dir && filepath.Base(base) == snapshotsDir)) {
				result = use
				break
			}
		}
		m := mentionRule{result: result, dir: dir, rel: rel, base: base, static: mentionRegexp(forms, dir)}
		if rel != "" {
			m.script = mentionRegexp(append(forms, "../../"+rel), dir)
		} else {
			m.script = m.static
		}
		out = append(out, m)
	}
	return out
}

// mentionHits returns the mention rule of each protected path that text names. dirs holds
// the folders for the relative form. A nil dirs uses the folder of an execute_code script.
// The result has one rule for each ID, in policy order. A hit is core, except a hit of the
// skills folder or of a memory file of the data dir in a text that names no parent folder.
// A path in a joined form, as in Path.home()/'.tether'/'.env', is also a mention. See
// joinedPath.
func mentionHits(text string, dirs []string, st *policyState) []Pattern {
	if len(st.mentions) == 0 || text == "" {
		return nil
	}
	s := prepare(text)
	parent := parentMention.MatchString(s)
	joined := joinedPath.ReplaceAllString(s, "/")
	names := func(m mentionRule) bool {
		return m.matches(s, dirs) || (joined != s && m.matches(joined, dirs))
	}
	var out []Pattern
	for _, m := range st.mentions {
		if !names(m) || slices.ContainsFunc(out, func(p Pattern) bool { return p.ID == m.result.ID }) {
			continue
		}
		pat := m.result
		pat.Core = parent || !mentionSoft(m)
		out = append(out, pat)
	}
	return out
}

// joinedPath finds the join of two path parts in code: a quote, then a "/" or a ",", then a
// quote, as in Path.home()/'.tether'/'.env' and os.path.join(home, '.tether', '.env'). The end
// of a call, .expanduser(), and .resolve() can stand before the separator. Two items of a list
// also match, which is the safe side.
var joinedPath = regexp.MustCompile(`["'](?:\)|\.expanduser\(\)|\.resolve\(\))*\s*[/,]\s*["']`)

// parentMention finds a parent folder in a prepared text: "..", ".parent", or os.pardir. With
// it, a script can go from the skills folder to each other entry of the data dir. The text
// "..." is not a parent folder.
var parentMention = regexp.MustCompile(`(?:^|[^.])\.\.(?:[^.]|$)|\.parent|\bpardir\b`)

// mentionSoft is true when the entry of m is the skills folder or a memory file of the data
// dir.
func mentionSoft(m mentionRule) bool {
	if m.rel == "" {
		return false
	}
	rel := filepath.ToSlash(m.rel)
	return rel == skillsDir || strings.HasPrefix(rel, skillsDir+"/") || strings.HasPrefix(rel, memoryDir+"/")
}

// matches reports whether the prepared text s names the entry of m. A caller with folders
// replaces the script folder form with one form for each folder.
func (m mentionRule) matches(s string, dirs []string) bool {
	if dirs == nil {
		return m.script.MatchString(s)
	}
	if m.static.MatchString(s) {
		return true
	}
	if m.rel == "" || len(dirs) == 0 {
		return false
	}
	var forms []string
	for _, d := range dirs {
		if r, err := filepath.Rel(d, m.base); err == nil && r != "." {
			forms = append(forms, strings.ToLower(filepath.ToSlash(r)))
		}
	}
	return hasForm(s, forms, m.dir)
}

// hasForm reports whether s has one of forms at a path boundary. It matches as
// mentionRegexp(forms, dir) does, with no regexp to compile at each call: the folder forms
// change with each command.
func hasForm(s string, forms []string, dir bool) bool {
	for _, f := range forms {
		if f == "" {
			continue
		}
		for from := 0; from <= len(s)-len(f); {
			i := strings.Index(s[from:], f)
			if i < 0 {
				break
			}
			i += from
			end := i + len(f)
			before := i == 0 || !mentionNameByte(s[i-1])
			after := end == len(s) || !(mentionNameByte(s[end]) || (!dir && s[end] == '/'))
			if before && after {
				return true
			}
			from = i + 1
		}
	}
	return false
}

// mentionNameByte is true for a byte that continues a name: the set of mentionBefore.
func mentionNameByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '_' || b == '.' || b == '-'
}
