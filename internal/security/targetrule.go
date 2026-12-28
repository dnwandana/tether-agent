package security

import (
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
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

// unresolvedReadDescription returns the description of a read hit for a word that cannot be
// resolved.
func unresolvedReadDescription(path string) string {
	return "read of a file with the name of the secrets file " + path + "; the folder of the command is not known"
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

// tetherHomeLen returns the length of a leading $TETHER_HOME, ${TETHER_HOME}, or
// ${TETHER_HOME:-...} of a word, or 0. The word after ":-" can have its own braces.
func tetherHomeLen(w string) int {
	const plain, braced = "$TETHER_HOME", "${TETHER_HOME"
	if rest, ok := strings.CutPrefix(w, plain); ok && (rest == "" || rest[0] == '/') {
		return len(plain)
	}
	rest, ok := strings.CutPrefix(w, braced)
	if !ok || rest == "" || !strings.ContainsRune("}:-=+?#%/^,@", rune(rest[0])) {
		return 0
	}
	depth := 1
	for i := range len(rest) {
		switch rest[i] {
		case '{':
			depth++
		case '}':
			if depth--; depth == 0 {
				return len(braced) + i + 1
			}
		}
	}
	return 0
}

// expandTetherHome returns w with data in place of a leading $TETHER_HOME.
func expandTetherHome(w, data string) string {
	if n := tetherHomeLen(w); n > 0 {
		return data + w[n:]
	}
	return w
}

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
	// classRead is a read of the content of the secrets file. class never returns it.
	classRead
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
	// plain is true when the full command only prints. See plainPrint.
	plain bool
	// fact is true while the rule tests a word whose program gives only a fact about it.
	fact bool
	// secretRead is true while the rule tests a word whose content the program reads.
	secretRead bool
	// secretUse is true while the rule tests a word that names a file for a program that the
	// rule does not know, for example base64. Such a program can print the file.
	secretUse bool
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
	// dirs holds the union of the folders of all parts, for the paths in a ran text.
	dirs []string
	// named holds the clean paths in the data dir that the command names in an assignment
	// or in a cd word. named is nil when the command names no such path.
	named []string
	// readNames gives the result of namesSecrets for the command. It computes the result at
	// the first call only.
	readNames func() (named, secrets bool)
}

// copyReads holds the facts of a target scan that the regex rules need:
//   - the hits that come from a ran text
//   - the sources of the cp and install commands that the target rule read as a read of an
//     entry of the data dir
//
// A source of backups/, checkpoints/, or config.yaml is not such a read.
type copyReads struct {
	ids   map[string]bool // the rule IDs of the entries
	parts []copyPart
	ran   map[string]bool // the IDs that only the ran text gives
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

// targetScan returns the rules of the protected paths that the words and the ran text of p
// name. It also returns the facts of the scan for the regex rules.
func targetScan(p Parsed, o TargetOpts, st *policyState) (hits []Pattern, reads copyReads) {
	if !p.Read || len(st.raw.ProtectedPaths) == 0 {
		return nil, reads
	}
	// The resolve of the entries reads the disk, so a command with no word to test stops here.
	// Inline code needs an argument or a redirect too.
	if len(p.inputs) == 0 && !slices.ContainsFunc(p.Cmds, func(c SimpleCmd) bool { return len(c.Argv) > 1 || len(c.Redirs) > 0 }) {
		return nil, reads
	}
	entries := ResolveProtected(st.raw.ProtectedPaths)
	if len(entries) == 0 {
		return nil, reads
	}
	t := &targeter{st: st, p: p, entries: entries, byID: map[string]Pattern{},
		hits: map[string]Pattern{}, exact: map[string]bool{}, reads: copyReads{ids: map[string]bool{}, ran: map[string]bool{}},
		globReads: maxGlobReads, plain: plainPrint(p)}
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
	t.ranPaths()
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

// walk tests each part of the command with the list of its folders. Then it tests each input
// of a statement with no program with all folders.
func (t *targeter) walk(o TargetOpts) {
	words := t.namedWords()
	t.named = t.dataPaths(words, o)
	t.readNames = sync.OnceValues(func() (bool, bool) { return t.namesSecrets(words, o) })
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
		for _, dir := range cur.dirs {
			if !slices.Contains(t.dirs, dir) {
				t.dirs = append(t.dirs, dir)
			}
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
	// The list never loses a folder, so the last list has each folder of the command.
	t.secretRead = true
	for _, w := range t.p.inputs {
		if t.words >= maxTargetWords {
			break
		}
		t.words++
		t.word(w, d, func(class int) bool { return class == classUse }, nil, false, false, false)
	}
	t.secretRead = false
}

// namedWords returns the words that can name the data dir for the full command. They are the
// value of each assignment, the folder option of a wrapper, and each word of a cd or pushd
// part. The parsed command keeps no assignment, so the values come from the command text.
func (t *targeter) namedWords() []string {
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
	return words
}

// dataPaths returns the clean paths of words that are in the data dir.
func (t *targeter) dataPaths(words []string, o TargetOpts) []string {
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

// namesSecrets reports whether the command names the data dir for the read rule, and whether
// such a name can be the secrets file: the data dir, or a word that covers the file. The names
// are words, and the words of each for list, with the data dir in place of $TETHER_HOME.
func (t *targeter) namesSecrets(words []string, o TargetOpts) (named, secrets bool) {
	if t.st.dataDir == "" {
		return false, false
	}
	// A longer list costs too much to test, so the rule asks.
	if len(t.p.forItems) > maxTargetWords {
		return true, true
	}
	all := slices.Concat(words, t.p.forItems)
	for i, w := range all {
		all[i] = expandTetherHome(w, t.st.dataDir)
	}
	paths := t.dataPaths(all, o)
	for _, p := range paths {
		t.pathHits(p, func(e ProtectedEntry, _ bool) { secrets = secrets || t.secretsFile(e) })
	}
	return len(paths) > 0, secrets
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
	n := len(targetWords(c)) + len(scriptWrites(c))
	// The current folder of an extract or a patch is one more word.
	if writesHere(c) {
		n++
	}
	return n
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

// part tests the arguments and the redirects of one simple command. It also tests the current
// folder of an extract or a patch as a write. The hits of a part that gives only a fact about
// its files have the fact mark. A hit of a cd into a folder that the gate cannot name does not
// have that mark.
func (t *targeter) part(c SimpleCmd, d dirList) {
	t.fact = factOnly(c, t.p)
	defer func() { t.fact = false }()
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
		t.word(".", d, t.asks(c, "."), scriptEntry, false, t.plain && printProgram(c, t.p), true)
	}
	if writesHere(c) && t.words < maxTargetWords {
		t.words++
		t.word(".", d, writeAsks, nil, false, false, false)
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
			fact := t.fact
			t.fact = false
			for _, e := range t.cdFolderHits(w, d) {
				class := t.class(e)
				t.add(e, class, false, class == classUse || !t.softEntry(e))
			}
			t.fact = fact
		}
		t.secretRead = content && !isFilter && !t.fact
		t.secretUse = !isFilter && !t.fact && !readProgram(c, t.p) && !writerProgram(c, w)
		if t.word(w, d, t.asks(c, w), scriptEntry, copySrc, t.plain && printProgram(c, t.p), content && !isFilter) {
			read = append(read, w)
		}
	}
	t.pattern, t.urlWord, t.secretRead, t.secretUse = false, false, false, false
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

// redirects tests each redirect pair of c on its own, so the rule knows the operator. A pair
// that writes a file is never a fact.
func (t *targeter) redirects(c SimpleCmd, d dirList) {
	for i := 0; i+1 < len(c.Redirs); i += 2 {
		if t.words >= maxTargetWords {
			return
		}
		t.words++
		pair := []string{c.Redirs[i], c.Redirs[i+1]}
		fact := t.fact
		t.fact = factOnly(c, t.p) && !RedirectWrites(pair)
		// An input redirect gives the content of the file to each program.
		t.secretRead = !t.fact && strings.TrimLeft(pair[0], "0123456789") == "<"
		t.word(pair[1], d, func(class int) bool {
			return class == classUse || RedirectWrites(pair)
		}, nil, false, false, false)
		t.fact, t.secretRead = fact, false
	}
}

// secretsFile is true when e is the file .env of the data dir.
func (t *targeter) secretsFile(e ProtectedEntry) bool {
	if e.Dir {
		return false
	}
	fb := foldPath(e.Bases[0])
	return slices.ContainsFunc(t.roots, func(r string) bool { return fb == r+"/.env" })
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
// when the word is an argument word of a print program in a command that only prints.
// contentRead is true when the word is an argument word of a program that reads the content of
// its files, so the data dir as that word is a use of state.db. A word that hides its folder
// and names no entry counts as the data dir when the command names the data dir. read is true
// when a copy source named an entry as a read. While secretRead or secretUse is set, a word
// that names the secrets file also gets the read rule. A word that cannot be resolved gets that
// rule when the command names the data dir, or when the folder of the word can be the data dir.
// While secretRead is set, a word that hides its folder and names no entry gets it when a name
// of the command can be the secrets file, or when the word itself can be that file.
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
		// The test goes on, so a program that is not a read program also gets its write rule.
		if !parent && (t.secretRead || t.secretUse) && t.secretsFile(e) {
			t.add(e, classRead, true, !t.plain)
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
			if (t.secretRead || t.secretUse) && t.secretsFile(e) {
				named := tetherHomeLen(w) > 0 || t.inDataFolder(w, d)
				if !named {
					named, _ = t.readNames()
				}
				if named {
					t.add(e, classRead, false, !t.plain)
				}
			}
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
		if !hit && t.hidesFolder(w, d) {
			if len(t.named) > 0 {
				t.namedWord(add, asks, contentRead, printArg)
			}
			if t.secretRead {
				t.hiddenSecretsRead(t.hidesSecretsName(w, d))
			}
		}
	}
	return read
}

// hidesFolder is true when w is a path word whose folder the gate cannot name.
func (t *targeter) hidesFolder(w string, d dirList) bool {
	relative := !strings.HasPrefix(w, "/") && !strings.HasPrefix(w, "~")
	return !t.pattern && !t.urlWord && !strings.Contains(w, "://") &&
		(hasExpansion(w, t.st.home) || (d.hidden && relative))
}

// hiddenSecretsRead records the read rule for a word that hides its folder and names no entry.
// It does so only when named is true, or when a name of the command can be the secrets file.
func (t *targeter) hiddenSecretsRead(named bool) {
	i := slices.IndexFunc(t.entries, t.secretsFile)
	if i < 0 {
		return
	}
	if !named {
		_, named = t.readNames()
	}
	if named {
		t.add(t.entries[i], classRead, false, !t.plain)
	}
}

// hidesSecretsName is true when the last element of w has an expansion that can give the name
// of the secrets file, and the folder of w can be the data dir.
func (t *targeter) hidesSecretsName(w string, d dirList) bool {
	last := w[strings.LastIndex(w, "/")+1:]
	i := strings.IndexAny(last, "$`")
	if i < 0 || !strings.HasPrefix(".env", last[:i]) {
		return false
	}
	// A name such as "$x.log" is not ".env".
	if ext := path.Ext(last); ext != "" && ext != ".env" && !strings.ContainsAny(ext, "$`{})") {
		return false
	}
	return t.inDataFolder(w, d)
}

// inDataFolder is true when the folder part of the word w can be the data dir: the literal
// elements before the first glob or expansion name it, its globs match it, or a ".." after them
// can go back to it. A folder with an expansion that has no literal part in the data dir gives
// false, because each path of the disk fits it.
func (t *targeter) inDataFolder(w string, d dirList) bool {
	slash := strings.LastIndex(w, "/")
	if slash < 0 || t.st.dataDir == "" {
		return false
	}
	folder, _, _ := homeExpand(expandTetherHome(w[:slash], t.st.dataDir), t.st.home)
	if strings.HasPrefix(folder, "~") {
		return false
	}
	elems := strings.Split(folder, "/")
	n := slices.IndexFunc(elems, func(s string) bool { return strings.ContainsAny(s, "$`*?[") })
	if n < 0 {
		n = len(elems)
	}
	bases := []string{strings.Join(elems[:n], "/") + "/"}
	if !strings.HasPrefix(folder, "/") {
		bases = nil
		for _, dir := range d.dirs {
			bases = append(bases, dir+"/"+strings.Join(elems[:n], "/"))
		}
	}
	rest := elems[n:]
	isRoot := func(f string) bool { return slices.Contains(t.roots, f) }
	for _, base := range bases {
		forms := t.forms(base)
		switch {
		case slices.Contains(rest, ".."):
			if slices.ContainsFunc(forms, t.inData) {
				return true
			}
		case len(rest) == 0 || strings.ContainsAny(strings.Join(rest, ""), "$`"):
			if slices.ContainsFunc(forms, isRoot) {
				return true
			}
		default:
			if slices.ContainsFunc(forms, func(f string) bool { return t.globRoot(f, rest) }) {
				return true
			}
		}
	}
	if len(rest) == 0 || strings.ContainsAny(folder, "$`") {
		return false
	}
	// A link with another name can go to the data dir.
	i := slices.IndexFunc(t.entries, t.secretsFile)
	return i >= 0 && folderFinder(folder, d, &t.globReads)(t.entries[i])
}

// globRoot is true when the glob elements rest below the folded folder base match the data dir.
func (t *targeter) globRoot(base string, rest []string) bool {
	return slices.ContainsFunc(t.roots, func(r string) bool {
		tail, ok := strings.CutPrefix(r, strings.TrimSuffix(base, "/")+"/")
		if !ok {
			return false
		}
		names := strings.Split(tail, "/")
		for i, el := range rest {
			if el == "**" {
				return true
			}
			if i >= len(names) || !elementFits(foldPath(el), names[i]) {
				return false
			}
		}
		return len(rest) == len(names)
	})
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
// core for an argument word of a print program in a command that only prints.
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

// add records a hit with its core mark and its fact mark. The class gives the rule: the use
// rule, the read rule of the secrets file, or else the write rule. A resolved hit replaces an
// unresolved hit of the same ID. A core hit sets the mark of the stored hit. A use hit is a
// fact only when each call for its ID is made with t.fact, and such a call adds no core mark.
func (t *targeter) add(e ProtectedEntry, class int, resolved, core bool) {
	id := "protected_path_write_" + protectedSlug(e.Path)
	switch class {
	case classUse:
		id = "protected_path_use_" + protectedSlug(e.Path)
	case classRead:
		id = "protected_path_read_" + protectedSlug(e.Path)
	}
	prior, seen := t.hits[id]
	fact := class == classUse && t.fact
	core = (core && !fact) || prior.Core
	fact = fact && (!seen || prior.Fact)
	if t.exact[id] {
		if seen {
			prior.Core, prior.Fact = core, fact
			t.hits[id] = prior
		}
		return
	}
	var pat Pattern
	if resolved {
		var ok bool
		if pat, ok = t.byID[id]; !ok {
			pat = Pattern{ID: id, Description: "write to protected path " + e.Path}
		}
		t.exact[id] = true
	} else {
		desc := unresolvedDescription(e.Path)
		switch {
		case class == classRead:
			desc = unresolvedReadDescription(e.Path)
		case e.Dir:
			desc = unresolvedFolderDescription(e.Path)
		}
		pat = Pattern{ID: id, Description: desc}
	}
	pat.Core, pat.Fact = core, fact
	if !seen {
		t.order = append(t.order, id)
	}
	t.hits[id] = pat
}

// inlineHits returns the protected rules of the paths that the inline code of c names. The
// words of an interpreter with inline code do not show the paths of the code, so this uses the
// mention forms of a script, with the folders of the command for the relative form.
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
	return writeRules(mentionHits(text, dirs, st), st)
}

// writeRules returns hits with the write rule of the same path in place of each mention rule.
// Thus no mention rule ID reaches a shell command. The write rule keeps the core mark of the
// mention hit.
func writeRules(hits []Pattern, st *policyState) []Pattern {
	out := make([]Pattern, 0, len(hits))
	for _, h := range hits {
		if IsMentionPatternID(h.ID) {
			id := "protected_path_write_" + strings.TrimPrefix(h.ID, "protected_path_mention_")
			i := slices.IndexFunc(st.protected, func(p Pattern) bool { return p.ID == id })
			if i < 0 {
				continue
			}
			core := h.Core
			h = st.protected[i]
			h.Core = core
		}
		out = append(out, h)
	}
	return out
}

// addInline records a hit of inline code as a resolved and core hit.
func (t *targeter) addInline(pat Pattern) {
	pat.Core = true
	t.addHit(pat)
}

// addHit records a resolved hit of a text rule. It never removes a core mark. A text that a
// program runs gives more than a fact, so it removes the fact mark.
func (t *targeter) addHit(pat Pattern) {
	if t.exact[pat.ID] {
		if p, ok := t.hits[pat.ID]; ok {
			p.Core, p.Fact = p.Core || pat.Core, false
			t.hits[pat.ID] = p
		}
		return
	}
	pat.Core, pat.Fact = pat.Core || t.hits[pat.ID].Core, false
	t.exact[pat.ID] = true
	if _, seen := t.hits[pat.ID]; !seen {
		t.order = append(t.order, pat.ID)
	}
	t.hits[pat.ID] = pat
}

// ranPaths adds the hits of the protected paths that the ran text of the command names. The
// folder of one part counts for the text of another part, so it reads all texts one time with
// all folders.
func (t *targeter) ranPaths() {
	if len(t.p.ranText) == 0 {
		return
	}
	texts := make([]string, len(t.p.ranText))
	for i, r := range t.p.ranText {
		texts[i] = r.text
	}
	// The value is never nil, so the script folder form is not used.
	dirs := append([]string{}, t.dirs...)
	for _, pat := range writeRules(mentionHits(strings.Join(texts, "\n"), dirs, t.st), t.st) {
		if _, seen := t.hits[pat.ID]; !seen {
			t.reads.ran[pat.ID] = true
		}
		t.addHit(pat)
	}
}
