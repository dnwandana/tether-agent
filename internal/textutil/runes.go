// Package textutil holds the rune cuts that many packages share. It imports only the
// standard library.
package textutil

import "unicode/utf8"

// CutRunes returns s cut to at most n runes, with no mark.
func CutRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// EllipsizeRunes returns s cut to at most n runes. When it cuts, the last rune is "…".
func EllipsizeRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// TruncateMark keeps n runes of s and adds "…" when s has more than n runes.
func TruncateMark(s string, n int) string {
	if n < 0 {
		n = 0
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}
