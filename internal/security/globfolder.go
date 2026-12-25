package security

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// globWordFits reports whether the folder part of a glob word can name the folder of e.
// folder is the text before the last "/", in folded form, with the home folder in place of
// "~" and "$HOME". A folder that the function cannot compare fits, so the word is a hit.
func globWordFits(folder string, e ProtectedEntry) bool {
	if strings.ContainsAny(folder, "$`") || strings.HasPrefix(folder, "~") {
		return true
	}
	var word []string
	for w := range strings.SplitSeq(folder, "/") {
		switch w {
		case "", ".":
			continue
		case "..":
			return true
		}
		word = append(word, w)
	}
	for _, base := range e.Bases {
		parts := strings.Split(strings.TrimPrefix(foldPath(base), "/"), "/")
		parts = parts[:len(parts)-1]
		fits := true
		for i, j := len(word)-1, len(parts)-1; i >= 0 && j >= 0; i, j = i-1, j-1 {
			if word[i] == "**" {
				break
			}
			if !elementFits(word[i], parts[j]) {
				fits = false
				break
			}
		}
		if fits {
			return true
		}
	}
	return false
}

// elementFits reports whether one folded element of a glob word can match name. An element
// with a bracket, an extended glob, or a backslash fits each name, because the case fold and
// the quote removal change its meaning.
func elementFits(w, name string) bool {
	if strings.ContainsAny(w, `[(\`) {
		return true
	}
	ok, err := path.Match(w, name)
	return err != nil || ok
}

// expandFolder returns the real paths of the folders on the disk that the folder part of a
// glob word names. ok is false when the walk needs more than budget reads. A link that the
// command itself makes does not exist yet, so the walk does not see it.
func expandFolder(folder string, budget *int) (out []string, ok bool) {
	cur := []string{"/"}
	for el := range strings.SplitSeq(folder, "/") {
		if el == "" || el == "." {
			continue
		}
		var next []string
		add := func(p string, mode os.FileMode) {
			if mode&(os.ModeSymlink|os.ModeIrregular) != 0 {
				*budget--
				p = RealPath(p)
				fi, err := os.Stat(p)
				if err != nil {
					return
				}
				mode = fi.Mode()
			}
			if mode.IsDir() && !slices.Contains(next, p) {
				next = append(next, p)
			}
		}
		glob := strings.ContainsAny(el, "*?[(")
		for _, dir := range cur {
			if *budget <= 0 {
				return nil, false
			}
			if !glob {
				*budget--
				p := filepath.Join(dir, el)
				if fi, err := os.Lstat(p); err == nil {
					add(p, fi.Mode())
				}
				continue
			}
			f, err := os.Open(dir)
			if err != nil {
				continue
			}
			// An error gives the names before it, and a folder that the process cannot read
			// gives the command no names either.
			des, _ := f.ReadDir(*budget + 1)
			f.Close()
			*budget -= len(des)
			for _, de := range des {
				if *budget <= 0 {
					return nil, false
				}
				if elementFits(foldPath(el), foldPath(de.Name())) {
					add(filepath.Join(dir, de.Name()), de.Type())
				}
			}
		}
		cur = next
	}
	return cur, true
}

// folderFinder returns a function that reports whether the glob folder names, on the disk, the
// folder of an entry. It finds a symlink to the data dir with another name. It reads the disk
// at the first call only. A walk that uses up budget counts as a match. It does not find a
// symlink behind a relative word when the folder of the command is not known.
func folderFinder(folder string, d dirList, budget *int) func(ProtectedEntry) bool {
	var real []string
	read, over := false, false
	return func(e ProtectedEntry) bool {
		if !read {
			read = true
			roots := []string{""}
			if !strings.HasPrefix(folder, "/") {
				roots = d.dirs
			}
			for _, r := range roots {
				got, ok := expandFolder(r+"/"+folder, budget)
				if !ok {
					over = true
					break
				}
				real = append(real, got...)
			}
		}
		return over || slices.ContainsFunc(e.Bases, func(b string) bool {
			dir := foldPath(filepath.Dir(b))
			return slices.ContainsFunc(real, func(r string) bool { return foldPath(r) == dir })
		})
	}
}

// findPathOpts holds the tests of find that match the whole path of a file.
var findPathOpts = []string{"-path", "-wholename", "-ipath", "-iwholename"}

// findPathValues returns the values of the path tests of a find command that have a glob.
// A value is true when at least one of its tests has no "!" and no "-not" before it.
func findPathValues(c SimpleCmd) map[string]bool {
	if progBase(c) != "find" {
		return nil
	}
	var values map[string]bool
	for i := 1; i+1 < len(c.Argv); i++ {
		if !slices.Contains(findPathOpts, c.Argv[i]) || !strings.ContainsAny(c.Argv[i+1], "*?[") {
			continue
		}
		if values == nil {
			values = map[string]bool{}
		}
		negated := c.Argv[i-1] == "!" || c.Argv[i-1] == "-not"
		values[c.Argv[i+1]] = values[c.Argv[i+1]] || !negated
	}
	return values
}

// findPaths tests the path values of a find command. A "*" of such a value also matches "/"
// and a first ".", so the test compares the value with the full path that find prints for
// each file entry. It skips a negated value, because that value names the files to leave out.
func (t *targeter) findPaths(c SimpleCmd, values map[string]bool, d dirList) {
	var res []*regexp.Regexp
	for v, selects := range values {
		if selects {
			res = append(res, findPathRegexp(foldPath(v)))
		}
	}
	if len(res) == 0 || t.st.dataDir == "" {
		return
	}
	var starts []string
	for _, a := range c.Argv[1:] {
		if a == "-H" || a == "-L" || a == "-P" {
			continue
		}
		if a == "" || a[0] == '-' || a == "(" || a == "!" {
			break
		}
		starts = append(starts, a)
	}
	if len(starts) == 0 {
		starts = []string{"."}
	}
	for _, e := range t.entries {
		class := t.class(e)
		if e.Dir || class == classHome || !t.asks(c, "")(class) {
			continue
		}
		if slices.ContainsFunc(t.printedPaths(e, starts, d), func(p string) bool {
			return slices.ContainsFunc(res, func(re *regexp.Regexp) bool { return re.MatchString(p) })
		}) {
			t.add(e, class, false, true)
		}
	}
}

// printedPaths returns the folded paths that find can print for the file of e from the start
// folders of the command.
func (t *targeter) printedPaths(e ProtectedEntry, starts []string, d dirList) []string {
	var out []string
	for _, base := range e.Bases {
		fb := foldPath(base)
		parts := strings.Split(strings.TrimPrefix(fb, "/"), "/")
		for _, s := range starts {
			word, _, _ := homeExpand(s, t.st.home)
			fw := strings.TrimSuffix(foldPath(word), "/")
			paths, ok := targetPaths(s, d, t.st.home)
			for _, p := range paths {
				for _, f := range t.forms(p) {
					if rest, in := strings.CutPrefix(fb, strings.TrimSuffix(f, "/")+"/"); in {
						out = append(out, fw+"/"+rest)
					}
				}
			}
			if ok && !strings.ContainsAny(fw, "*?[") {
				continue
			}
			// The start folder is not known. Each folder above the entry can be the start.
			last := fw[strings.LastIndex(fw, "/")+1:]
			built := strings.ContainsAny(fw, "$`~*?[")
			if built {
				out = append(out, fb)
			}
			for k := range parts {
				tail := "/" + strings.Join(parts[k:], "/")
				switch {
				case built:
					out = append(out, tail, "."+tail)
				case last == "." || last == ".." || (k > 0 && parts[k-1] == last):
					out = append(out, fw+tail)
				}
			}
		}
	}
	return out
}

// findPathRegexp returns the regexp of a folded path value of find. A bracket expression
// matches each character, which only adds hits.
func findPathRegexp(v string) *regexp.Regexp {
	v = strings.ToValidUTF8(v, "?")
	var b strings.Builder
	b.WriteString("(?s)^")
	for i := 0; i < len(v); i++ {
		switch v[i] {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		case '[':
			if end := bracketEnd(v, i); end > 0 {
				b.WriteString(".")
				i = end
				continue
			}
			b.WriteString(`\[`)
		case '\\':
			if i+1 < len(v) {
				i++
			}
			b.WriteString(regexp.QuoteMeta(v[i : i+1]))
		default:
			b.WriteString(regexp.QuoteMeta(v[i : i+1]))
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}
