package security

import (
	"path"
	"path/filepath"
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
	// pattern is true when the word is a pattern of find, which the shell does not expand.
	pattern bool
	// globReads is the count of the disk reads that are left for the folder globs.
	globReads int
}

// copyReads holds the sources of the cp and install commands that the target rule read as a
// read of an entry of the data dir.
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

// walk tests each part of the command with the list of its folders.
func (t *targeter) walk(o TargetOpts) {
	d := newDirList(o.Workdir)
	if o.RelativeUnknown {
		d.unknown = true
	}
	var override dirList
	left := 0
	for _, c := range t.p.Cmds {
		d.step(c, t.p, t.st.home)
		cur := d
		if left > 0 {
			cur = override
			left--
		}
		if c.inner > 0 {
			if fc := cur.forCmd(c); fc.unknown && !cur.unknown {
				override = fc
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
				t.word(w, cur, writeAsks, nil, false, false)
			}
			continue
		}
		t.part(c, cur)
	}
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
		_, t.pattern = pathValues[w]
		if t.word(w, d, t.asks(c, w), scriptEntry, copySrc, printProgram(c, t.p)) {
			read = append(read, w)
		}
	}
	t.pattern = false
	if len(read) > 0 {
		t.reads.parts = append(t.reads.parts, copyPart{argv: c.Argv, words: read})
	}
	t.findPaths(c, pathValues, d)
	t.redirects(c, d)
	// A file that the script of sed or awk writes is inside the script word.
	for _, w := range writes {
		if t.words >= maxTargetWords {
			return
		}
		t.words++
		t.word(w, d, writeAsks, nil, false, false)
	}
	for _, pat := range inlineHits(c, t.p, d, t.st) {
		t.addInline(pat)
	}
	if d.unknown {
		t.inlineUnresolved(c)
	}
}

// inlineUnresolved tests the names in the inline code of c when the folder list is unknown.
// A relative name in the code then cannot be resolved, so it is a hit for a file of the data
// dir with the same name, as a word of the command is.
func (t *targeter) inlineUnresolved(c SimpleCmd) {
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
		t.unresolved(name, dirList{}, func(e ProtectedEntry) {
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
		}, nil, false, false)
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
// when the word is an argument word of a print program. read is true when a copy source named
// an entry as a read.
func (t *targeter) word(w string, d dirList, asks func(class int) bool, scriptEntry func(ProtectedEntry) bool, copySrc, printArg bool) (read bool) {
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
		if copySrc && ok && !parent && class == classData && !IsCredentialFile(e.Path) {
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
	}
	if !ok {
		t.unresolved(w, d, func(e ProtectedEntry) {
			class := t.class(e)
			if class == classData && scriptEntry != nil && scriptEntry(e) {
				return
			}
			if asks(class) {
				t.add(e, class, false, true)
			}
		})
	}
	return read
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

// unresolved calls add for each file entry of the data dir that a word with an unknown
// folder can name. d holds the folders of the command for the folder globs of the word.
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
		base := foldPath(e.Bases[0])
		name := path.Base(base)
		rel := ""
		for _, r := range t.roots {
			if after, ok := strings.CutPrefix(base, r+"/"); ok {
				rel = after
				break
			}
		}
		switch {
		case rel != "" && (fw == rel || strings.HasSuffix(fw, "/"+rel)),
			last == name, strings.HasPrefix(last, name+"-"),
			glob && globMatch(last, name) && folderFits(e):
			add(e)
		}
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
		pat = Pattern{ID: id, Description: unresolvedDescription(e.Path)}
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
