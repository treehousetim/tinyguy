package errorlog

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// pyWhitespace is what Python's \s matches in a str pattern (Unicode whitespace, and the
// separators \x1c-\x1f); Go's \s is ASCII only. Log lines and repositories' files are text
// from anywhere, so the patterns ported from Python keep Python's meaning.
const pyWhitespace = `\t\n\v\f\r\x1c-\x1f \x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}`

// PyRE compiles a pattern written for Python's re module: \s and \S are Python's
// whitespace (also inside a character class) and \d is any Unicode decimal digit, as in
// Python. Lookarounds and backreferences aren't supported by Go: those checks are code.
func PyRE(pattern string) *regexp.Regexp {
	var b strings.Builder
	inClass := false
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		if c == '\\' && i+1 < len(pattern) {
			n := pattern[i+1]
			i++
			switch {
			case n == 's' && inClass:
				b.WriteString(pyWhitespace)
			case n == 's':
				b.WriteString("[" + pyWhitespace + "]")
			case n == 'S' && !inClass:
				b.WriteString("[^" + pyWhitespace + "]")
			case n == 'd':
				b.WriteString(`\p{Nd}`)
			default:
				b.WriteByte('\\')
				b.WriteByte(n)
			}
			continue
		}
		switch {
		case c == '[' && !inClass:
			inClass = true
			b.WriteByte(c)
			// a ] right after [ or [^ is a literal
			if i+1 < len(pattern) && pattern[i+1] == '^' {
				b.WriteByte('^')
				i++
			}
			if i+1 < len(pattern) && pattern[i+1] == ']' {
				b.WriteString(`\]`)
				i++
			}
			continue
		case c == ']' && inClass:
			inClass = false
		}
		b.WriteByte(c)
	}
	return regexp.MustCompile(b.String())
}

// Python's \b is Unicode-aware (a word character is a letter, a digit or _ in any script);
// Go's \b is ASCII only, so in Go "ÉERROR" has a boundary before the E and in Python it
// doesn't. Go's regexp has no lookarounds to say it, so the patterns that need \b use
// these two instead of PyRE.

// HasWord reports whether s holds one of words as a whole word: Python's
// re.search(r"\bWORD\b|\bOTHER\b", s). Each word starts and ends with a word character.
func HasWord(s string, words ...string) bool {
	for _, w := range words {
		for from := 0; from <= len(s)-len(w); {
			i := strings.Index(s[from:], w)
			if i < 0 {
				break
			}
			i += from
			if boundaryBefore(s, i) && boundaryAfter(s, i+len(w)) {
				return true
			}
			_, size := utf8.DecodeRuneInString(s[i:])
			from = i + size
		}
	}
	return false
}

// SearchAtWord reports whether re, anchored with ^, matches where Python's \b holds before
// a word character: Python's re.search(r"\b(?:" + pattern + ")", s) for a pattern that
// starts with a word character.
func SearchAtWord(re *regexp.Regexp, s string) bool {
	for i, r := range s {
		if isWordRune(r) && boundaryBefore(s, i) && re.MatchString(s[i:]) {
			return true
		}
	}
	return false
}
