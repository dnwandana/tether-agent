package telegram

import (
	"regexp"
	"strings"
	"unicode"
)

const (
	// tailMaxLines is the number of output lines under a long terminal call.
	tailMaxLines = 2
	// tailMaxRunes is the longest output line under a long terminal call.
	tailMaxRunes = 80
)

var (
	// tailANSI matches the CSI, OSC, and two-byte escape codes. The OSC form must come before
	// the two-byte form, because the two-byte form also matches the start of an OSC code.
	tailANSI = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]`)
	// tailEnvValue matches NAME=value in a command line.
	tailEnvValue = regexp.MustCompile(`\b([A-Z_][A-Z0-9_]*)=(\S+)`)
	// tailEnvSecret matches NAME=value for a name in any case that holds a word of the
	// Redactor list (envAssignRe), so the two rules agree.
	tailEnvSecret = regexp.MustCompile(`(?i)\b([a-z0-9_]{0,50}(?:api_?key|token|secret|password|passwd|credential|auth)[a-z0-9_]{0,50})=(\S+)`)
	// tailKeyBegin matches the first line of a private key block.
	tailKeyBegin = regexp.MustCompile(`-----BEGIN[A-Z ]*PRIVATE KEY-----`)
	// tailKeyEnd matches the last line of a private key block.
	tailKeyEnd = regexp.MustCompile(`-----END[A-Z ]*PRIVATE KEY-----`)
)

// TailText returns the last output lines of a running terminal call for the status message:
// at most 2 lines of at most 80 runes, with no indent. raw is the last part of the output,
// and mid is true when raw starts in the middle of the output. The text loses its first
// line when mid is true, its escape codes, and its control characters. redact runs on the
// whole text, then mask (the group mask, nil in a private chat), and then each NAME=value gets
// NAME=***: an upper-case name, and a name in any case with a secret word. partial gives the length of a known
// secret that starts at the end of the open last line, and that part is held back. An
// open private key block and each line after it are dropped. The redactor masks only a
// block with its BEGIN line and its END line, so when raw starts inside a key, the END
// line with no BEGIN line before it and each line before it are dropped.
func TailText(raw []byte, mid bool, redact func(string) string, mask func(string) string, partial func(string) int) []string {
	s := string(raw)
	if mid {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			return nil
		}
		s = s[i+1:]
	}
	s = strings.ToValidUTF8(s, "")
	s = tailANSI.ReplaceAllString(s, "")
	closed := strings.HasSuffix(s, "\n")

	lines := strings.Split(s, "\n")
	for i, l := range lines {
		l = strings.TrimSuffix(l, "\r")
		if j := strings.LastIndexByte(l, '\r'); j >= 0 {
			l = l[j+1:]
		}
		l = strings.Map(func(r rune) rune {
			if r == '\t' {
				return ' '
			}
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				return -1
			}
			return r
		}, l)
		lines[i] = l
	}
	s = strings.Join(lines, "\n")

	if redact != nil {
		s = redact(s)
	}
	if mask != nil {
		s = mask(s)
	}
	s = tailEnvValue.ReplaceAllString(s, "${1}=***")
	s = tailEnvSecret.ReplaceAllString(s, "${1}=***")

	lines = strings.Split(s, "\n")
	if !closed && partial != nil {
		last := lines[len(lines)-1]
		if n := partial(last); n > 0 && n <= len(last) {
			lines[len(lines)-1] = last[:len(last)-n]
		}
	}

	// The last END line with no open BEGIN line before it closes a key that started before
	// raw. That line and the lines before it can hold the end of the key body.
	open, cut := false, 0
	for i, l := range lines {
		switch {
		case tailKeyBegin.MatchString(l):
			open = true
		case tailKeyEnd.MatchString(l):
			if !open {
				cut = i + 1
			}
			open = false
		}
	}
	lines = lines[cut:]

	for i, l := range lines {
		if !tailKeyBegin.MatchString(l) {
			continue
		}
		ended := false
		for _, after := range lines[i+1:] {
			if strings.HasPrefix(after, "-----END") {
				ended = true
				break
			}
		}
		if !ended {
			lines = lines[:i]
			break
		}
	}

	var out []string
	for i := len(lines) - 1; i >= 0 && len(out) < tailMaxLines; i-- {
		l := strings.TrimRight(lines[i], " ")
		if strings.TrimSpace(l) == "" {
			continue
		}
		if r := []rune(l); len(r) > tailMaxRunes {
			l = string(r[:tailMaxRunes])
		}
		out = append(out, l)
	}
	if len(out) == 0 {
		return nil
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}
