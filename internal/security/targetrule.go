package security

import (
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The target rule works on the parsed command. A regex rule needs a writer program before an
// absolute path. This rule resolves each path word of the parsed command against the
// protected entries, and it decides by the class of the entry and by the program.

// TargetOpts holds the folder facts of the caller for the target rule.
type TargetOpts struct {
	// Workdir is the work folder of the command. "" means that the folder is not known.
	Workdir string
	// RelativeUnknown handles each relative word as a word that cannot be resolved.
	RelativeUnknown bool
}

// maxTargetWords is the most words of one command that the target rule tests.
const maxTargetWords = 512

// maxGlobReads is the most disk reads for the folder globs of one command.
const maxGlobReads = 4096

// whyTooManyWords is the reason text of a command with more words.
const whyTooManyWords = "the command has more than 512 words"

// unresolvedDescription returns the description of a hit for a word that cannot be resolved.
func unresolvedDescription(path string) string {
	return "write to a file with the name of the protected path " + path + "; the folder of the command is not known"
}

// unresolvedFolderDescription returns the description of a hit for a word that cannot be
// resolved and that names a protected folder.
func unresolvedFolderDescription(path string) string {
	return "use of a path with the name of the protected folder " + path + "; the folder of the command is not known"
}

// urlPrograms holds the programs whose words are URLs. Only the output file of such a
// program is a path.
var urlPrograms = map[string]bool{"curl": true, "wget": true, "http": true, "lynx": true, "w3m": true}

// assignValue finds the value of each assignment in a command text. It also finds a word of
// the form name=value of each other command, which only adds named paths.
var assignValue = regexp.MustCompile(`(?:^|[\s;&|(])[A-Za-z_][A-Za-z0-9_]*\+?=("[^"]*"|'[^']*'|[^\s;&|)]*)`)

// leadAssign finds one assignment of a literal value at the start of a command text. The
// main shell always runs it before each other part.
var leadAssign = regexp.MustCompile(`^\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)=("[^"$` + "`" + `\\*?\[\s]*"|'[^'\\*?\[\s$]*'|[^\s;&|<>()"'$` + "`" + `\\*?\[{}]*)[ \t]*(?:;|\n|&&)`)

// varChange finds the words that can change a variable with no plain assignment.
var varChange = regexp.MustCompile(`\b(?:eval|source|read|mapfile|readarray|declare|typeset|local|getopts|let|unset|trap|readonly|IFS)\b|(?:^|[\s;&|(])\.\s|printf\s+-v|\$\{!|\$\(\(|\(\(`)

// resolveVars returns the parts of p with each leading "$NAME" of a word replaced by its
// value. It uses only a variable that the start of the command sets to a literal value, and
// that the command does not name again except to read it. Each other word stays as it is.
func resolveVars(p Parsed) []SimpleCmd {
	vars := map[string]string{}
	rest := p.text
	for {
		m := leadAssign.FindStringSubmatchIndex(rest)
		if m == nil {
			break
		}
		name, val := rest[m[2]:m[3]], rest[m[4]:m[5]]
		if len(val) >= 2 && (val[0] == '"' || val[0] == '\'') {
			val = val[1 : len(val)-1]
		}
		if val != "" {
			vars[name] = val
		}
		rest = rest[m[1]:]
	}
	if len(vars) == 0 || varChange.MatchString(p.text) {
		return p.Cmds
	}
	for name := range vars {
		// Each other place of the name must be a plain read.
		reads := len(regexp.MustCompile(`\$(?:`+name+`\b|\{`+name+`\})`).FindAllString(p.text, -1))
		if len(regexp.MustCompile(`\b`+name+`\b`).FindAllString(p.text, -1)) != reads+1 {
			delete(vars, name)
		}
	}
	resolve := func(words []string) []string {
		out := slices.Clone(words)
		for i, w := range out {
			head, tail, slash := strings.Cut(w, "/")
			val, ok := vars[strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(head, "$"), "{"), "}")]
			if !ok || !strings.HasPrefix(head, "$") {
				continue
			}
			out[i] = val
			if slash {
				out[i] += "/" + tail
			}
		}
		return out
	}
	out := slices.Clone(p.Cmds)
	for i := range out {
		// The text of "bash -c" runs in a new shell, which can have no such variable.
		if out[i].Depth > 0 {
			continue
		}
		out[i].Argv, out[i].Redirs = resolve(out[i].Argv), resolve(out[i].Redirs)
	}
	return out
}

// The classes of a protected entry.
const (
	classHome = iota
	classData
	classUse
)

// targeter holds the state of one targetHits call.
type targeter struct {
	st      *policyState
	p       Parsed
	entries []ProtectedEntry
	byID    map[string]Pattern
	roots   []string // the folded forms of the data dir
	words   int
	order   []string
	hits    map[string]Pattern
	exact   map[string]bool // the IDs that have a resolved hit
	reads   copyReads
	// written holds the words of the current part as the command has them, before
	// resolveVars.
	written []string
	// pattern is true when the word is a pattern of find, which the shell does not expand.
	pattern bool
	// urlWord is true when the word is an argument of a program that gets a URL and is
	// not the output file of that program.
	urlWord bool
	// globReads is the count of the disk reads that are left for the folder globs.
	globReads int
	// named holds the clean paths in the data dir that the command names in an assignment
	// or in a cd word. named is nil when the command names no such path.
	named []string
}

// copyReads holds the sources of the cp and install commands that the target rule read as a
// read of an entry of the data dir. A source of backups/, checkpoints/, or config.yaml is not
// such a read.
type copyReads struct {
	ids   map[string]bool // the rule IDs of the entries
	parts []copyPart
}

// copyPart is one cp or install command with the source words that are such a read.
type copyPart struct {
	argv  []string
	words []string
}

// targetHits returns the rules of the protected paths that the words of p name.
func targetHits(p Parsed, o TargetOpts, st *policyState) []Pattern {
	hits, _ := targetScan(p, o, st)
	return hits
}

// targetScan returns the rules of the protected paths that the words of p name, and the
// sources of a cp or install command that are a read.
func targetScan(p Parsed, o TargetOpts, st *policyState) (hits []Pattern, reads copyReads) {
	if !p.Read || len(st.raw.ProtectedPaths) == 0 {
		return nil, reads
	}
	// The resolve of the entries reads the disk, so a command with no word to test stops here.
	// Inline code needs an argument or a redirect too.
	if !slices.ContainsFunc(p.Cmds, func(c SimpleCmd) bool { return len(c.Argv) > 1 || len(c.Redirs) > 0 }) {
		return nil, reads
	}
	entries := ResolveProtected(st.raw.ProtectedPaths)
	if len(entries) == 0 {
		return nil, reads
	}
	t := &targeter{st: st, p: p, entries: entries, byID: map[string]Pattern{},
		hits: map[string]Pattern{}, exact: map[string]bool{}, reads: copyReads{ids: map[string]bool{}}, globReads: maxGlobReads}
	for _, pat := range st.protected {
		t.byID[pat.ID] = pat
	}
	if st.dataDir != "" {
		for _, r := range []string{absClean(st.dataDir), RealPath(absClean(st.dataDir))} {
			if f := foldPath(r); !slices.Contains(t.roots, f) {
				t.roots = append(t.roots, f)
			}
		}
	}
	t.walk(o)
	out := make([]Pattern, 0, len(t.order))
	for _, id := range t.order {
		out = append(out, t.hits[id])
	}
	return out, t.reads
}

// addsFlag is true when d has a flag that cur does not have: d is unknown and cur is known,
// or d is hidden and cur is not.
func (d dirList) addsFlag(cur dirList) bool {
	return (d.unknown && !cur.unknown) || (d.hidden && !cur.hidden)
}

// walk tests each part of the command with the list of its folders.
func (t *targeter) walk(o TargetOpts) {
	t.named = t.namedDataPaths(o)
	written := t.p.Cmds
	t.p.Cmds = resolveVars(t.p)
	d := newDirList(o.Workdir)
	if o.RelativeUnknown {
		d.unknown = true
	}
	var override dirList
	left := 0
	for i, c := range t.p.Cmds {
		t.written = written[i].Argv
		d.step(c, t.p, t.st.home)
		cur := d
		if left > 0 {
			cur = override
			left--
		}
		if c.inner > 0 {
			if fc := cur.forCmd(c); fc.addsFlag(cur) {
				override = fc
				// An unknown list can still have the work folder. Keep it, so a relative
				// word gets the same hits as with no wrapper.
				if cur.unknown {
					override.dirs = cur.dirs
				}
				left = max(left, c.inner)
			}
			t.redirects(c, cur)
			// The reader tests the inner command as its own part. Only the output files of
			// the wrapper are words of the wrapper part.
			for _, w := range wrapperOutputs(c) {
				if t.words >= maxTargetWords {
					return
				}
				t.words++
				t.word(w, cur, writeAsks, nil, false, false, false)
			}
			continue
		}
		t.part(c, cur)
	}
}

// namedDataPaths returns the paths in the data dir that the command names: the value of each
// assignment, the folder option of a wrapper, and each word of a cd or pushd part. The parsed command keeps no assignment,
// so the values come from the command text.
func (t *targeter) namedDataPaths(o TargetOpts) []string {
	if t.st.dataDir == "" {
		return nil
	}
	var words []string
	for _, m := range assignValue.FindAllStringSubmatch(t.p.text, -1) {
		v := m[1]
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		words = append(words, v)
	}
	for _, c := range t.p.Cmds {
		if names := folderOpts[progBase(c)]; c.inner > 0 && len(names) > 0 {
			got, _, _ := wrapperOptions(c)
			for _, o := range got {
				if slices.Contains(names, o.name) && o.val != "" {
					words = append(words, o.val)
				}
			}
		}
		if name := progBase(c); name != "cd" && name != "pushd" {
			continue
		}
		for _, a := range c.Argv[1:] {
			if !strings.HasPrefix(a, "-") {
				words = append(words, a)
			}
		}
	}
	d := newDirList(o.Workdir)
	var out []string
	for _, w := range words {
		paths, _ := targetPaths(w, d, t.st.home)
		for _, p := range paths {
			clean := absClean(p)
			if !slices.Contains(out, clean) && slices.ContainsFunc(t.forms(p), t.inData) {
				out = append(out, clean)
			}
		}
	}
	return out
}

// namedSoft is true when each named data path is in the skills folder or the memory folder
// of the data dir.
func (t *targeter) namedSoft() bool {
	return !slices.ContainsFunc(t.named, func(p string) bool {
		f := foldPath(p)
		return !slices.ContainsFunc(t.roots, func(r string) bool {
			return slices.ContainsFunc([]string{r + "/" + skillsDir, r + "/" + memoryDir}, func(soft string) bool {
				return f == soft || strings.HasPrefix(f, soft+"/")
			})
		})
	})
}

// partWords returns the count of the words that walk tests in the part c. The word limit of
// Classify uses the same count, so the rule tests each word of a command under the limit.
func partWords(c SimpleCmd) int {
	if c.inner > 0 {
		return len(c.Redirs)/2 + len(wrapperOutputs(c))
	}
	return len(targetWords(c)) + len(scriptWrites(c))
}

// asks returns the class rule for the word w of the part c.
func (t *targeter) asks(c SimpleCmd, w string) func(class int) bool {
	return func(class int) bool {
		switch class {
		case classUse:
			return true
		case classData:
			return !readProgram(c, t.p)
		}
		return writerProgram(c, w)
	}
}

// writeAsks is the class rule for a file that the command writes, such as the output file of
// a wrapper or the file of a sed w command. A hit in each class asks, as for a write redirect.
func writeAsks(int) bool { return true }

// cdFolderHits returns the folder entries of the data dir that the word w of a cd or pushd
// part can name, when the gate cannot name the folder: the word hides its folder, or its last
// element is a glob.
func (t *targeter) cdFolderHits(w string, d dirList) []ProtectedEntry {
	if t.st.dataDir == "" || w == "" || strings.HasPrefix(w, "-") {
		return nil
	}
	paths, ok := targetPaths(w, d, t.st.home)
	var out []ProtectedEntry
	if !ok {
		// A cd word names the folder itself, so the test adds one element.
		out = t.folderWordHits(w+"/.", d)
	}
	for _, p := range paths {
		i := strings.LastIndex(p, "/")
		last := strings.ToLower(p[i+1:])
		if i < 0 || !strings.ContainsAny(last, "*?[") {
			continue
		}
		folder := p[:i]
		if folder == "" {
			folder = "/"
		}
		forms := t.forms(folder)
		for _, e := range t.entries {
			if !e.Dir || t.class(e) == classHome || slices.ContainsFunc(out, func(o ProtectedEntry) bool { return o.Path == e.Path }) {
				continue
			}
			if slices.ContainsFunc(e.Bases, func(b string) bool {
				return slices.Contains(forms, foldPath(filepath.Dir(b))) && globMatch(last, strings.ToLower(filepath.Base(b)))
			}) {
				out = append(out, e)
			}
		}
	}
	return out
}

// part tests the arguments and the redirects of one simple command.
func (t *targeter) part(c SimpleCmd, d dirList) {
	exempt, known := false, false
	exemptFn := func() bool {
		if !known {
			exempt, known = t.scriptExempt(c, d), true
		}
		return exempt
	}
	scriptEntry := func(e ProtectedEntry) bool {
		return exemptFn() && t.scriptDir(e)
	}
	writes := scriptWrites(c)
	srcs, copyOK := copySources(c, t.p)
	var read []string
	pathValues := findPathValues(c)
	srcLeft := map[string]int{}
	if copyOK {
		for _, s := range srcs {
			srcLeft[s]++
		}
	}
	cd := progBase(c) == "cd" || progBase(c) == "pushd"
	content := contentRead(c, t.p)
	filter, hasFilter, searchesFolder := filterOperand(c)
	if searchesFolder && content && t.words < maxTargetWords {
		t.words++
		t.word(".", d, t.asks(c, "."), scriptEntry, false, printProgram(c, t.p), true)
	}
	for _, w := range targetWords(SimpleCmd{Argv: c.Argv}) {
		if t.words >= maxTargetWords {
			return
		}
		t.words++
		copySrc := false
		if srcLeft[w] > 0 {
			srcLeft[w]--
			copySrc = true
		}
		// The pattern of grep and the filter of jq name no file that the program reads.
		isFilter := hasFilter && w == filter
		if isFilter {
			hasFilter = false
		}
		_, t.pattern = pathValues[w]
		t.urlWord = urlPrograms[progBase(c)] && plainProgram(c, t.p) && !writerProgram(c, w)
		if file, ok := urlFile(c, w); ok {
			w, t.urlWord = file, false
		}
		// A cd into a protected folder that the gate cannot name asks as a write of the
		// folder, because the later words are plain file names.
		if cd {
			for _, e := range t.cdFolderHits(w, d) {
				class := t.class(e)
				t.add(e, class, false, class == classUse || !t.softEntry(e))
			}
		}
		if t.word(w, d, t.asks(c, w), scriptEntry, copySrc, printProgram(c, t.p), content && !isFilter) {
			read = append(read, w)
		}
	}
	t.pattern, t.urlWord = false, false
	if len(read) > 0 {
		// The caller looks for these words in the command text.
		for i, w := range read {
			if j := slices.Index(c.Argv, w); j >= 0 {
				read[i] = t.written[j]
			}
		}
		t.reads.parts = append(t.reads.parts, copyPart{argv: t.written, words: read})
	}
	t.findPaths(c, pathValues, d)
	t.redirects(c, d)
	// A file that the script of sed or awk writes is inside the script word.
	for _, w := range writes {
		if t.words >= maxTargetWords {
			return
		}
		t.words++
		t.word(w, d, writeAsks, nil, false, false, false)
	}
	for _, pat := range inlineHits(c, t.p, d, t.st) {
		t.addInline(pat)
	}
	if d.unknown {
		t.inlineUnresolved(c, d)
	}
}

// inlineUnresolved tests the names in the inline code of c when the folder list is unknown.
// A relative name in the code then cannot be resolved, so it is a hit for a file of the data
// dir with the same name, as a word of the command is. d is the folder list of the part, so
// a name in inline code behind a hidden cd is tested as a word of the command is.
func (t *targeter) inlineUnresolved(c SimpleCmd, d dirList) {
	text, ok := hasInlineCode(c)
	if !ok {
		return
	}
	if text == "" {
		text = t.p.text
	}
	seen := map[string]bool{}
	for name := range strings.FieldsFuncSeq(text, func(r rune) bool { return !codeNameRune(r) }) {
		// An absolute name and a name in the home folder have a mention form.
		if seen[name] || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "~") {
			continue
		}
		seen[name] = true
		t.unresolved(name, d, func(e ProtectedEntry) {
			t.add(e, t.class(e), false, true)
		})
	}
}

// codeNameRune is true for a character of a relative path name in code. The other characters
// are the path boundary of the mention forms.
func codeNameRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_.-/~", r)
}

// redirects tests each redirect pair of c on its own, so the rule knows the operator.
func (t *targeter) redirects(c SimpleCmd, d dirList) {
	for i := 0; i+1 < len(c.Redirs); i += 2 {
		if t.words >= maxTargetWords {
			return
		}
		t.words++
		pair := []string{c.Redirs[i], c.Redirs[i+1]}
		t.word(pair[1], d, func(class int) bool {
			return class == classUse || RedirectWrites(pair)
		}, nil, false, false, false)
	}
}

// scriptDir is true when e is the skills folder or the scripts folder of the data dir.
func (t *targeter) scriptDir(e ProtectedEntry) bool {
	if !e.Dir || t.st.dataDir == "" {
		return false
	}
	f := foldPath(strings.TrimSuffix(e.Path, "/"))
	for _, n := range []string{skillsDir, scriptsDir} {
		if f == foldPath(filepath.Join(t.st.dataDir, n)) {
			return true
		}
	}
	return false
}

// softEntry is true when e is the skills folder of the data dir or a memory file of the
// data dir. A wrong write there is visible and can be reversed.
func (t *targeter) softEntry(e ProtectedEntry) bool {
	for _, b := range e.Bases {
		fb := foldPath(strings.TrimSuffix(b, "/"))
		for _, r := range t.roots {
			if fb == r+"/"+skillsDir || strings.HasPrefix(fb, r+"/"+skillsDir+"/") {
				return true
			}
			if strings.HasPrefix(fb, r+"/"+memoryDir+"/") {
				return true
			}
		}
	}
	return false
}

// copySourceAsks is true when e is the backups folder, the checkpoints folder, or
// config.yaml of the data dir. A copy of such an entry asks, as a copy of a credential
// file does.
func (t *targeter) copySourceAsks(e ProtectedEntry) bool {
	fb := foldPath(strings.TrimSuffix(e.Bases[0], "/"))
	return slices.ContainsFunc(t.roots, func(r string) bool {
		return fb == r+"/"+backupsDir || fb == r+"/"+checkpointsDir || fb == r+"/config.yaml"
	})
}

// scriptExempt is true when c runs a script file that is inside the skills folder or the
// scripts folder of the data dir.
func (t *targeter) scriptExempt(c SimpleCmd, d dirList) bool {
	script, ok := scriptRun(c)
	if !ok {
		return false
	}
	paths, ok := targetPaths(script, d, t.st.home)
	if !ok || len(paths) == 0 {
		return false
	}
	for _, p := range paths {
		e, hit := MatchProtected(p, t.entries)
		if !hit || !t.scriptDir(e) {
			return false
		}
	}
	return true
}

// word tests one word. asks says for a class whether the hit asks. scriptEntry, when it is
// set, says that a data dir entry is the folder of the script that the command runs.
// copySrc is true when the word is a source of a cp or install command. printArg is true
// when the word is an argument word of a print program. contentRead is true when the word is
// an argument word of a program that reads the content of its files, so the data dir as that
// word is a use of state.db. A word that hides its folder and names no entry counts as the
// data dir when the command names the data dir. read is true when a copy source named an
// entry as a read.
func (t *targeter) word(w string, d dirList, asks func(class int) bool, scriptEntry func(ProtectedEntry) bool, copySrc, printArg, contentRead bool) (read bool) {
	paths, ok := targetPaths(w, d, t.st.home)
	add := func(e ProtectedEntry, parent bool) {
		class := t.class(e)
		core := true
		if parent {
			class = classData
		} else if class == classUse {
			core = !printArg
		} else {
			core = !t.softEntry(e)
		}
		if !parent && class == classData && scriptEntry != nil && scriptEntry(e) {
			return
		}
		if copySrc && ok && !parent && class == classData && !IsCredentialFile(e.Path) && !t.copySourceAsks(e) {
			t.reads.ids["protected_path_write_"+protectedSlug(e.Path)] = true
			read = true
			return
		}
		if asks(class) {
			t.add(e, class, true, core)
		}
	}
	for _, p := range paths {
		t.pathHits(p, add)
		if contentRead && t.namesData(p) {
			t.dataRead(printArg)
		}
	}
	if !ok {
		hit := false
		t.unresolved(w, d, func(e ProtectedEntry) {
			hit = true
			class := t.class(e)
			if class == classData && scriptEntry != nil && scriptEntry(e) {
				return
			}
			// A folder hit has the marks of a resolved hit of the entry. A file hit is core.
			core := true
			if e.Dir {
				core = !t.softEntry(e)
				if class == classUse {
					core = !printArg
				}
			}
			if asks(class) {
				t.add(e, class, false, core)
			}
		})
		relative := !strings.HasPrefix(w, "/") && !strings.HasPrefix(w, "~")
		if !hit && len(t.named) > 0 && !t.pattern && !t.urlWord && !strings.Contains(w, "://") &&
			(hasExpansion(w, t.st.home) || (d.hidden && relative)) {
			t.namedWord(add, asks, contentRead, printArg)
		}
	}
	return read
}

// namedWord records the hit of a word that hides its folder in a command that names the data
// dir. The word counts as the data dir. When each named path is in a soft entry, the word
// counts as a path in that entry.
func (t *targeter) namedWord(add func(ProtectedEntry, bool), asks func(class int) bool, contentRead, printArg bool) {
	if !t.namedSoft() {
		t.pathHits(absClean(t.st.dataDir), add)
		if contentRead {
			t.dataRead(printArg)
		}
		return
	}
	named := foldPath(t.named[0])
	i := slices.IndexFunc(t.entries, func(e ProtectedEntry) bool {
		return t.softEntry(e) && slices.ContainsFunc(e.Bases, func(b string) bool {
			fb := foldPath(strings.TrimSuffix(b, "/"))
			return fb == named || strings.HasPrefix(named, fb+"/") || strings.HasPrefix(fb, named+"/")
		})
	})
	if i >= 0 && asks(classData) {
		t.add(t.entries[i], classData, true, false)
	}
}

// namesData is true when the resolved path p is the data dir itself, or when its last
// element is a glob that can name the data dir.
func (t *targeter) namesData(p string) bool {
	i := strings.LastIndex(p, "/")
	last := p[i+1:]
	if !strings.ContainsAny(last, "*?[") {
		return slices.ContainsFunc(t.forms(p), func(f string) bool { return slices.Contains(t.roots, f) })
	}
	folder := p[:i]
	if folder == "" {
		folder = "/"
	}
	forms := t.forms(folder)
	pat := strings.ToLower(last)
	return slices.ContainsFunc(t.roots, func(r string) bool {
		return slices.Contains(forms, path.Dir(r)) && globMatch(pat, strings.ToLower(path.Base(r)))
	})
}

// dataRead records a read of the content of the data dir as a use of state.db. The hit is not
// core for an argument word of a print program.
func (t *targeter) dataRead(printArg bool) {
	i := slices.IndexFunc(t.entries, func(e ProtectedEntry) bool { return !e.Dir && t.class(e) == classUse })
	if i >= 0 {
		t.add(t.entries[i], classUse, true, !printArg)
	}
}

// covering calls add for the first entry that covers p. When that entry is not a core entry,
// it also calls add for each other entry, because a symlink in the skills folder can name a
// core entry. It returns false when no entry covers p.
func (t *targeter) covering(p string, add func(ProtectedEntry, bool)) bool {
	all := matchAllProtected(p, t.entries)
	for i, e := range all {
		if i > 0 && !t.softEntry(all[0]) {
			break
		}
		add(e, false)
	}
	return len(all) > 0
}

// pathHits calls add for each protected entry that the resolved path names.
func (t *targeter) pathHits(p string, add func(ProtectedEntry, bool)) {
	i := strings.LastIndex(p, "/")
	last := p[i+1:]
	if strings.ContainsAny(last, "*?[") {
		folder := p[:i]
		if folder == "" {
			folder = "/"
		}
		t.covering(folder, add)
		forms := t.forms(folder)
		pat := strings.ToLower(last)
		parents := map[string]bool{}
		for _, e := range t.entries {
			for _, b := range e.Bases {
				if slices.Contains(forms, foldPath(filepath.Dir(b))) && globMatch(pat, strings.ToLower(filepath.Base(b))) {
					add(e, false)
					break
				}
				// The glob can name a folder of the data dir that holds e. The parent rule
				// gives one hit for each such folder: the first entry in it, in policy order.
				if child, ok := t.globParent(foldPath(b), forms, pat); ok {
					if !parents[child] {
						parents[child] = true
						add(e, true)
					}
					break
				}
			}
		}
		return
	}
	if t.covering(p, add) {
		return
	}
	// A parent of a protected path of the data dir.
	forms := t.forms(p)
	inData := false
	for _, f := range forms {
		if t.inData(f) {
			inData = true
		}
	}
	if !inData {
		return
	}
	for _, e := range t.entries {
		for _, b := range e.Bases {
			fb := foldPath(b)
			if slices.ContainsFunc(forms, func(f string) bool { return strings.HasPrefix(fb, f+"/") }) {
				add(e, true)
				return
			}
		}
	}
}

// globParent returns the folder that holds the folded path fb, is directly in one of the
// folded folders forms, matches the glob pat, and is the data dir or is in it.
func (t *targeter) globParent(fb string, forms []string, pat string) (string, bool) {
	for _, f := range forms {
		prefix := f + "/"
		if f == "/" {
			prefix = f
		}
		rest, ok := strings.CutPrefix(fb, prefix)
		if !ok {
			continue
		}
		name, _, deeper := strings.Cut(rest, "/")
		if !deeper || name == "" {
			continue
		}
		child := prefix + name
		if t.inData(child) && globMatch(pat, strings.ToLower(name)) {
			return child, true
		}
	}
	return "", false
}

// forms returns the folded clean form and the folded real paths of p.
func (t *targeter) forms(p string) []string {
	clean := absClean(p)
	var out []string
	for _, f := range []string{clean, RealPath(rawAbs(p)), RealPath(clean)} {
		if f = foldPath(f); !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// inData is true when the folded path is the data dir or is in it.
func (t *targeter) inData(f string) bool {
	return slices.ContainsFunc(t.roots, func(r string) bool { return f == r || strings.HasPrefix(f, r+"/") })
}

// class returns the class of an entry.
func (t *targeter) class(e ProtectedEntry) int {
	if t.st.dataDir == "" {
		return classHome
	}
	under := false
	for _, b := range e.Bases {
		if fb := foldPath(b); slices.ContainsFunc(t.roots, func(r string) bool { return strings.HasPrefix(fb, r+"/") }) {
			under = true
		}
	}
	if !under {
		return classHome
	}
	name := filepath.Base(e.Bases[0])
	direct := slices.Contains(t.roots, foldPath(filepath.Dir(e.Bases[0])))
	if direct && ((!e.Dir && name == "state.db") || (e.Dir && name == snapshotsDir)) {
		return classUse
	}
	return classData
}

// relData returns the folded path of e relative to the data dir, or "" when e is not in the
// data dir.
func (t *targeter) relData(e ProtectedEntry) string {
	base := foldPath(e.Bases[0])
	for _, r := range t.roots {
		if after, ok := strings.CutPrefix(base, r+"/"); ok {
			return after
		}
	}
	return ""
}

// folderWordHits returns the folder entries of the data dir that w names behind an expansion,
// or with a relative path in a hidden folder. It also returns the folder entries that a glob
// in the folder part of w names: the folder of the entry or a folder below it. An entry of
// the data class needs one more path element, because a word such as "update" alone is
// usually not a path.
func (t *targeter) folderWordHits(w string, d dirList) []ProtectedEntry {
	if t.st.dataDir == "" || t.pattern || t.urlWord || strings.Contains(w, "://") {
		return nil
	}
	full, _, _ := homeExpand(w, t.st.home)
	relative := !strings.HasPrefix(full, "/") && !strings.HasPrefix(full, "~")
	elems := strings.Split(w, "/")
	var out []ProtectedEntry
	for _, e := range t.entries {
		class := t.class(e)
		rel := t.relData(e)
		if !e.Dir || class == classHome || rel == "" {
			continue
		}
		names := strings.Split(rel, "/")
		for i := 0; i+len(names) <= len(elems); i++ {
			same := true
			for j, n := range names {
				same = same && foldPath(elems[i+j]) == n
			}
			// A final slash names the folder as a destination, so it counts as one more element.
			more := strings.HasSuffix(w, "/") || slices.ContainsFunc(elems[i+len(names):], func(s string) bool { return s != "" })
			if !same || (class == classData && !more) {
				continue
			}
			if hasExpansion(strings.Join(elems[:i], "/"), t.st.home) || (d.hidden && relative) {
				out = append(out, e)
				break
			}
		}
	}
	slash := strings.LastIndex(full, "/")
	if slash <= 0 {
		return out
	}
	folder, last := full[:slash], full[slash+1:]
	if !strings.ContainsAny(folder, "*?[") || strings.ContainsAny(folder, "$`") || strings.HasPrefix(folder, "~") ||
		(d.unknown && !strings.HasPrefix(folder, "/")) {
		return out
	}
	onDisk := dirFinder(folder, d, &t.globReads)
	for _, e := range t.entries {
		class := t.class(e)
		if !e.Dir || class == classHome || t.relData(e) == "" || (class == classData && last == "") ||
			slices.ContainsFunc(out, func(o ProtectedEntry) bool { return o.Path == e.Path }) {
			continue
		}
		if globDirFits(foldPath(folder), e) && onDisk(e) {
			out = append(out, e)
		}
	}
	return out
}

// unresolved calls add for each file entry of the data dir that a word with an unknown
// folder can name. It also calls add for each folder entry of the data dir that the word
// names behind an expansion or in a hidden folder. d holds the folders of the command for
// these tests and for the folder globs of the word.
func (t *targeter) unresolved(w string, d dirList, add func(ProtectedEntry)) {
	if t.st.dataDir == "" {
		return
	}
	fw := foldPath(w)
	last := fw[strings.LastIndex(fw, "/")+1:]
	glob := strings.ContainsAny(last, "*?[")
	// The folder of a glob word. A word with no folder fits each entry.
	full, _, _ := homeExpand(w, t.st.home)
	folder, slash := "", strings.LastIndex(full, "/")
	if slash >= 0 {
		folder = full[:slash]
	}
	onDisk := folderFinder(folder, d, &t.globReads)
	folderFits := func(e ProtectedEntry) bool {
		return slash < 0 || globWordFits(foldPath(folder), e) || (!t.pattern && onDisk(e))
	}
	for _, e := range t.entries {
		if e.Dir || t.class(e) == classHome {
			continue
		}
		name := path.Base(foldPath(e.Bases[0]))
		rel := t.relData(e)
		switch {
		case rel != "" && (fw == rel || strings.HasSuffix(fw, "/"+rel)),
			last == name, strings.HasPrefix(last, name+"-"),
			glob && globMatch(last, name) && folderFits(e):
			add(e)
		}
	}
	for _, e := range t.folderWordHits(w, d) {
		add(e)
	}
}

// add records a hit with its core mark. A resolved hit replaces an unresolved hit of the
// same ID. A core hit sets the mark of the stored hit.
func (t *targeter) add(e ProtectedEntry, class int, resolved, core bool) {
	id := "protected_path_write_" + protectedSlug(e.Path)
	if class == classUse {
		id = "protected_path_use_" + protectedSlug(e.Path)
	}
	if t.exact[id] {
		if core {
			if pat, ok := t.hits[id]; ok && !pat.Core {
				pat.Core = true
				t.hits[id] = pat
			}
		}
		return
	}
	priorCore := t.hits[id].Core
	var pat Pattern
	if resolved {
		var ok bool
		if pat, ok = t.byID[id]; !ok {
			pat = Pattern{ID: id, Description: "write to protected path " + e.Path}
		}
		t.exact[id] = true
	} else {
		desc := unresolvedDescription(e.Path)
		if e.Dir {
			desc = unresolvedFolderDescription(e.Path)
		}
		pat = Pattern{ID: id, Description: desc}
	}
	pat.Core = core || priorCore
	if _, seen := t.hits[id]; !seen {
		t.order = append(t.order, id)
	}
	t.hits[id] = pat
}

// inlineHits returns the protected rules of the paths that the inline code of c names. The
// words of an interpreter with inline code do not show the paths of the code, so this uses the
// mention forms of a script, with the folders of the command for the relative form. A mention
// hit becomes the write rule of the same path, so no mention rule ID reaches a shell command.
func inlineHits(c SimpleCmd, p Parsed, list dirList, st *policyState) []Pattern {
	text, ok := hasInlineCode(c)
	if !ok {
		return nil
	}
	if text == "" {
		text = p.text
	}
	// The value is never nil, so the script folder form is not used.
	dirs := append([]string{}, list.dirs...)
	hits := mentionHits(text, dirs, st)
	out := make([]Pattern, 0, len(hits))
	for _, h := range hits {
		if IsMentionPatternID(h.ID) {
			id := "protected_path_write_" + strings.TrimPrefix(h.ID, "protected_path_mention_")
			found := false
			for _, pat := range st.protected {
				if pat.ID == id {
					h, found = pat, true
					break
				}
			}
			if !found {
				continue
			}
		}
		out = append(out, h)
	}
	return out
}

// addInline records a hit of inline code as a resolved and core hit.
func (t *targeter) addInline(pat Pattern) {
	pat.Core = true
	if t.exact[pat.ID] {
		if p, ok := t.hits[pat.ID]; ok && !p.Core {
			p.Core = true
			t.hits[pat.ID] = p
		}
		return
	}
	t.exact[pat.ID] = true
	if _, seen := t.hits[pat.ID]; !seen {
		t.order = append(t.order, pat.ID)
	}
	t.hits[pat.ID] = pat
}
