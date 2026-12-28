package security

import (
	"path"
	"slices"
	"strings"
)

// The owner chat reads its input as the words of the owner, so an agent that starts it could
// approve its own actions. The rule reads the parts of the command and not the raw text,
// because "tether chat" is common in the text of a search or of a commit message.
//
// The rule does not see a copy of the binary with another name. It reads a script file only
// when the same command writes it.

// chatLoose finds the chat command in a text that a program can run. The flags and the list
// form of a script, such as ["tether", "chat"], can come between the two words.
const chatLoose = `\btether["'` + "`" + `),\]\s]+(?:-\S+\s+(?:[^\s-]\S*\s+)?)*["'\[(]*chat(?:$|[^\w-])`

// chatShells holds the shells. A shell with no script file runs its standard input.
var chatShells = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ash": true, "ksh": true, "fish": true,
	"csh": true, "tcsh": true,
}

// chatStdinRunners holds the other programs that run the text of their standard input or of
// a file.
var chatStdinRunners = map[string]bool{"at": true, "batch": true, "crontab": true, "parallel": true}

// chatTextRunners holds the programs that can run a part of one of their words. The reader
// reads the text of a shell -c, of eval, and of a wrapper as its own part.
var chatTextRunners = map[string]bool{
	"tmux": true, "screen": true, "expect": true, "parallel": true, "find": true, "socat": true,
	"xterm": true, "make": true, "vim": true, "vi": true, "nvim": true, "ex": true, "ed": true,
	"osascript": true, "systemd-run": true,
}

// chatProse holds the programs that read or store their words and do not run them.
var chatProse = map[string]bool{
	"rg": true, "git": true, "gh": true, "sed": true, "gsed": true, "mkdir": true, "touch": true,
	"rm": true, "cp": true, "mv": true, "tree": true, "pgrep": true, "which": true, "type": true,
	"whereis": true, "man": true,
}

// startsOwnerChat reports whether a command that the reader read can start "tether chat".
func startsOwnerChat(p Parsed, loose func(string) bool) bool {
	stdin := false
	for i, c := range p.Cmds {
		if len(c.Argv) == 0 || c.Data {
			continue
		}
		words := make([]string, len(c.Argv))
		for i, w := range c.Argv {
			words[i] = prepare(w)
		}
		if chatWords(words) {
			return true
		}
		name := path.Base(words[0])
		if code, ok := hasInlineCode(c); ok {
			// Empty code comes from the standard input.
			stdin = stdin || code == ""
			if looseText(code, loose) {
				return true
			}
		}
		if (chatTextRunners[name] || awkNames[name]) &&
			(slices.ContainsFunc(words[1:], func(w string) bool { return loose(stripEscapes(w)) || loose(w) }) ||
				slices.ContainsFunc(c.Argv[1:], func(w string) bool { return looseDecoded(w, loose) })) {
			return true
		}
		stdin = stdin || chatStdinRunners[name] || (runsShell(c) && runsStdin(p, i))
	}
	// The rule reads each text that the command runs alone, because the other parts of the
	// command can name "tether chat" as plain text.
	if slices.ContainsFunc(p.ranText, func(t ranPiece) bool { return looseText(t.text, loose) }) {
		return true
	}
	if !stdin {
		return false
	}
	// The view has no text that the command only prints or stores.
	return looseText(p.View, loose)
}

// looseText reports whether the text of a program has the chat command: as it is, with no
// quotes and escapes, or in a decoded form.
func looseText(raw string, loose func(string) bool) bool {
	s := prepare(raw)
	return loose(s) || loose(stripEscapes(s)) || looseDecoded(raw, loose)
}

// looseDecoded reports whether a decoded form of raw has the chat command. A program can
// write a character of the command as an escape, for example "\x63" for "c". The decode
// reads the raw text, because prepare makes "\U" lower case.
func looseDecoded(raw string, loose func(string) bool) bool {
	return slices.ContainsFunc(decodeRounds(raw), func(dec string) bool { return loose(prepare(dec)) })
}

// chatWords reports whether the prepared words of one part run tether with the chat command.
// A program that the rule does not know can run its words, as "systemd-run tether chat".
func chatWords(words []string) bool {
	name := path.Base(words[0])
	prose := chatProse[name] || (readPlain[name] && name != "test" && name != "[")
	for i, w := range words {
		if path.Base(w) != "tether" || (i > 0 && prose) {
			continue
		}
		rest := words[i+1:]
		if i > 0 && name == "xargs" && len(rest) == 0 {
			return true
		}
		if i > 0 {
			if len(rest) > 0 && rest[0] == "chat" {
				return true
			}
			continue
		}
		// The value of a flag can come before the command word, so each later flag is skipped
		// with and without a value.
		for j, a := range rest {
			if a == "chat" {
				return true
			}
			// A command word that the shell makes at run time can be chat.
			if strings.ContainsAny(a, "$`*?[") {
				return true
			}
			if strings.HasPrefix(a, "-") || (j > 0 && strings.HasPrefix(rest[j-1], "-")) {
				continue
			}
			break
		}
	}
	return false
}

// stdinFile reports whether the file a gives the text of the standard input or of a process
// substitution.
func stdinFile(a string) bool {
	if strings.HasPrefix(a, "<(") {
		return true
	}
	if !strings.HasPrefix(a, "/dev/") && !strings.HasPrefix(a, "/proc/") {
		return false
	}
	// The other names in these folders are files, for example in /dev/shm.
	a = path.Clean(a)
	return a == "/dev/stdin" || strings.HasPrefix(a, "/dev/fd/") ||
		(strings.HasPrefix(a, "/proc/") && strings.Contains(a, "/fd/"))
}
