package sessions

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// queryPart is one operator or one quoted word of a plain query.
type queryPart struct {
	text string
	op   bool
}

// queryFilter matches NEAR and a filter for the column of messages_fts. FTS5 also accepts white
// space before the parenthesis and around the colon.
var queryFilter = regexp.MustCompile(`\bNEAR\s*\(|(?i:(?:^|[\s({])content\s*\}?\s*:)`)

var querySyntax = strings.NewReplacer(`"`, " ", "(", " ", ")", " ", "*", " ")

// plainQuery builds a query of quoted words and operators from a query that
// FTS5 refused. ok is false when the caller must keep the first error: the
// plain form can have another meaning than the query, or no word stays.
func plainQuery(query string) (plain string, ok bool) {
	tokens := queryTokens(query)
	bare := make([]string, len(tokens))
	for i, token := range tokens {
		bare[i] = token
		if quotedLen(token) == len(token) {
			bare[i] = `""`
		}
	}
	// NEAR, a column filter, and -word limit the result, and plain words lose that limit.
	if queryFilter.MatchString(strings.Join(bare, " ")) {
		return "", false
	}
	var parts []queryPart
	var paren, operator bool
	for _, token := range tokens {
		quoted := quotedLen(token) == len(token)
		if !quoted {
			t := strings.TrimLeft(token, "(")
			if len(t) > 1 && t[0] == '-' && t[1] != '-' {
				return "", false
			}
			paren = paren || strings.ContainsAny(token, "()")
		}
		word := strings.TrimSpace(querySyntax.Replace(token))
		if !quoted && (word == "AND" || word == "OR" || word == "NOT") {
			operator = true
			parts = append(parts, queryPart{text: word, op: true})
			continue
		}
		if !strings.ContainsFunc(word, isWordRune) {
			continue
		}
		text := `"` + word + `"`
		if i := strings.LastIndexByte(token, '*'); i >= 0 && !strings.ContainsFunc(token[i+1:], func(r rune) bool {
			return isWordRune(r) || r == '_' || r == '"'
		}) {
			text += "*"
		}
		parts = append(parts, queryPart{text: text})
	}
	// Without the parentheses, the operators can group the words differently.
	if paren && operator {
		return "", false
	}
	return joinQuery(parts)
}

// queryTokens splits the query at white space. A quoted phrase stays one token.
func queryTokens(query string) []string {
	var tokens []string
	for {
		query = strings.TrimLeftFunc(query, unicode.IsSpace)
		if query == "" {
			return tokens
		}
		n := quotedLen(query)
		if n == 0 {
			if n = strings.IndexFunc(query, unicode.IsSpace); n < 0 {
				n = len(query)
			}
		}
		tokens = append(tokens, query[:n])
		query = query[n:]
	}
}

// quotedLen returns the length of the quoted token at the start of s, or 0. A
// quoted token is a phrase in quotes with at most one * that ends at white space
// or at the end of s.
func quotedLen(s string) int {
	if !strings.HasPrefix(s, `"`) {
		return 0
	}
	i := strings.IndexByte(s[1:], '"')
	if i < 0 {
		return 0
	}
	n := i + 2
	if n < len(s) && s[n] == '*' {
		n++
	}
	if n < len(s) {
		if r, _ := utf8.DecodeRuneInString(s[n:]); !unicode.IsSpace(r) {
			return 0
		}
	}
	return n
}

// isWordRune uses the Unicode classes, so words of all scripts stay.
func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// joinQuery repairs the operators that the dropped words left and joins the
// parts. ok is false when no valid query keeps the meaning.
func joinQuery(parts []queryPart) (string, bool) {
	for len(parts) > 0 && parts[len(parts)-1].op {
		parts = parts[:len(parts)-1]
	}
	for len(parts) > 0 && parts[0].op && parts[0].text != "NOT" {
		parts = parts[1:]
	}
	// FTS5 has no unary NOT.
	if len(parts) == 0 || parts[0].op {
		return "", false
	}
	var out, run []string
	for _, p := range parts {
		if p.op {
			if len(run) == 0 || run[len(run)-1] != p.text {
				run = append(run, p.text)
			}
			continue
		}
		if len(run) == 2 && run[0] == "AND" && run[1] == "NOT" {
			run = run[1:]
		}
		if len(run) > 1 {
			return "", false
		}
		out = append(append(out, run...), p.text)
		run = run[:0]
	}
	return strings.Join(out, " "), true
}
