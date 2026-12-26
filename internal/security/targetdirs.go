package security

import (
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// maxTargetDirs is the most folders of a dirList. Each relative cd can double the list.
const maxTargetDirs = 16

// dirList is the list of the folders in which a simple command can run. unknown is true
// when the command can also run in a folder that the list does not have. hidden is true
// when the main shell went to a folder that the gate cannot name. A hidden list is unknown.
type dirList struct {
	dirs    []string
	unknown bool
	hidden  bool
}

// cdpathSet finds an assignment of CDPATH in a command text. With CDPATH, a relative cd
// can go to a folder that the list does not have.
var cdpathSet = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])CDPATH\+?=`)

// newDirList returns the list for a work folder. An empty work folder gives an unknown list.
func newDirList(workdir string) dirList {
	if workdir == "" {
		return dirList{unknown: true}
	}
	return dirList{dirs: []string{filepath.Clean(workdir)}}
}

// homeExpand replaces a leading ~, $HOME, or ${HOME} with home. The form must be the full
// word, or a "/" must come after it. matched is true when the word has such a form. ok is
// false when the word has the form and home is empty.
func homeExpand(word, home string) (out string, matched, ok bool) {
	for _, form := range []string{"${HOME}", "$HOME", "~"} {
		if !strings.HasPrefix(word, form) {
			continue
		}
		rest := word[len(form):]
		if rest != "" && rest[0] != '/' {
			continue
		}
		if home == "" {
			return word, true, false
		}
		return home + rest, true, true
	}
	return word, false, true
}

// hasExpansion is true when s has a "$", a backtick, or a "~" form that homeExpand does not
// resolve.
func hasExpansion(s, home string) bool {
	out, _, ok := homeExpand(s, home)
	return !ok || strings.ContainsAny(out, "$`") || strings.HasPrefix(out, "~")
}

// hide records that the main shell went to a folder that the gate cannot name.
func (d *dirList) hide() {
	d.unknown, d.hidden = true, true
}

func (d *dirList) has(dir string) bool {
	return slices.Contains(d.dirs, dir)
}

// step updates the list for one simple command. A cd can fail, so step never removes a folder.
// It sets hidden only for a cd in the main shell that goes to a folder that it cannot name.
func (d *dirList) step(c SimpleCmd, p Parsed, home string) {
	if len(c.Argv) == 0 {
		return
	}
	name := path.Base(c.Argv[0])
	if name != "cd" && name != "pushd" && name != "popd" {
		return
	}
	if c.Depth > 0 || c.outside {
		d.unknown = true
		return
	}
	// A cd of an other part can run outside the main shell. The list then stays unknown, and
	// this cd of the main shell still counts.
	if p.CdOutsideMain {
		d.unknown = true
	}
	if name == "popd" {
		d.hide()
		return
	}
	// The folder of the word still goes into the list.
	if cdpathSet.MatchString(p.text) {
		d.hide()
	}
	word := ""
	for _, a := range c.Argv[1:] {
		if a == "-" {
			d.hide()
			return
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		word = a
		break
	}
	if word == "" || (name == "pushd" && strings.HasPrefix(word, "+")) {
		if name == "pushd" {
			d.hide()
			return
		}
		word = "~"
	}
	word, _, ok := homeExpand(word, home)
	// MoveDir does not refuse a glob, so this function does.
	if !ok || strings.ContainsAny(word, "*?[") {
		d.hide()
		return
	}
	snapshot := append([]string(nil), d.dirs...)
	for _, dir := range snapshot {
		next, known := MoveDir(dir, true, []string{word})
		if !known {
			d.hide()
			return
		}
		if d.has(next) {
			continue
		}
		if len(d.dirs) >= maxTargetDirs {
			d.unknown = true
			return
		}
		d.dirs = append(d.dirs, next)
	}
	if len(snapshot) == 0 {
		if strings.ContainsAny(word, "$`~") {
			d.hide()
			return
		}
		if filepath.IsAbs(word) {
			d.dirs = append(d.dirs, filepath.Clean(word))
		}
	}
}

// folderOpts holds the options of a wrapper that run the command behind it in another folder
// or with another root folder. The list behind such an option is unknown. A login option runs
// the command in the home folder of the target user. A -w or -r of nsenter with no value uses
// the folder of the target process, so the option alone also makes the list unknown.
var folderOpts = map[string][]string{
	"env":     {"-C", "--chdir"},
	"sudo":    {"-D", "--chdir", "-R", "--chroot", "-i", "--login"},
	"su":      {"-", "-l", "--login"},
	"runuser": {"-", "-l", "--login"},
	"unshare": {"-w", "--wd", "-R", "--root"},
	"nsenter": {"-w", "--wd", "-r", "--root"},
	"docker":  {"-w", "--workdir"},
	"podman":  {"-w", "--workdir", "--root"},
}

// wrapperOptions returns the options of the wrapper part c as the reader reads them, so an
// option of the inner command is not an option of the wrapper. pos holds the words that are
// not options, for a wrapper that reads options after them. ok is false when c is not a
// wrapper or has an option that the table does not know. A trap part uses the default arm:
// its options come before the action word.
func wrapperOptions(c SimpleCmd) (got []optVal, pos []string, ok bool) {
	name := progBase(c)
	s := wrapperTable[name]
	if s == nil {
		return nil, nil, false
	}
	ws := c.Argv[1:]
	ls := make([]bool, len(ws))
	for i := range ls {
		ls[i] = true
	}
	r := &reader{out: &Parsed{}}
	switch s.form {
	case formScript, formSu:
		got, pos, _, ok = r.scanAll(s, name, ws, ls)
		return got, pos, ok
	case formExec:
		var n int
		if got, n, ok = r.scan(s, name, ws, ls); !ok {
			return got, nil, false
		}
		if name != "kubectl" && n < len(ws) && ws[n] == "container" {
			n++
		}
		if n >= len(ws) || ws[n] != "exec" {
			return got, nil, true
		}
		var more []optVal
		if name == "kubectl" {
			more, _, _, ok = r.scanAll(s, name, ws[n+1:], ls[n+1:])
		} else {
			more, _, ok = r.scan(s, name, ws[n+1:], ls[n+1:])
		}
		return append(got, more...), nil, ok
	case formSSH:
		// OpenSSH reads options again after the host, unless "--" came before the host.
		var n int
		if got, n, ok = r.scan(s, name, ws, ls); !ok || n+1 >= len(ws) {
			return got, nil, ok
		}
		if _, dashed := findOpt(got, "--"); dashed {
			return got, nil, true
		}
		more, _, ok := r.scan(s, name, ws[n+1:], ls[n+1:])
		return append(got, more...), nil, ok
	}
	got, _, ok = r.scan(s, name, ws, ls)
	return got, nil, ok
}

// forCmd returns the list for the command behind the wrapper part c. The list is unknown
// and hidden behind chroot and behind an option of folderOpts. It does not change the receiver.
func (d dirList) forCmd(c SimpleCmd) dirList {
	name := progBase(c)
	if name == "chroot" {
		return dirList{unknown: true, hidden: true}
	}
	names := folderOpts[name]
	if len(names) == 0 {
		return d
	}
	got, _, ok := wrapperOptions(c)
	if !ok || slices.ContainsFunc(got, func(o optVal) bool { return slices.Contains(names, o.name) }) {
		return dirList{unknown: true, hidden: true}
	}
	return d
}

// targetPaths returns the paths that a word of a command can name. The paths are not
// cleaned. ok is false when the word cannot be resolved.
func targetPaths(word string, d dirList, home string) (paths []string, ok bool) {
	if word == "" || strings.HasPrefix(word, "-") {
		return nil, true
	}
	word, _, hok := homeExpand(word, home)
	if !hok {
		return nil, false
	}
	if strings.ContainsAny(word, "$`") || strings.HasPrefix(word, "~") {
		return nil, false
	}
	if i := strings.LastIndex(word, "/"); i >= 0 && strings.ContainsAny(word[:i], "*?[") {
		return nil, false
	}
	if strings.HasPrefix(word, "/") {
		return []string{word}, true
	}
	for _, dir := range d.dirs {
		paths = append(paths, dir+"/"+word)
	}
	return paths, !d.unknown
}

// targetWords returns the words of a command that can name a path: each argument, its
// values, and the redirect targets.
func targetWords(c SimpleCmd) []string {
	var out []string
	if len(c.Argv) > 1 {
		for _, w := range c.Argv[1:] {
			out = append(out, w)
			if i := strings.Index(w, "="); i > 0 {
				out = append(out, w[i+1:])
			}
			if len(w) > 2 && w[0] == '-' && w[1] != '-' {
				out = append(out, w[2:])
			}
		}
	}
	for i := 1; i < len(c.Redirs); i += 2 {
		out = append(out, c.Redirs[i])
	}
	return out
}
