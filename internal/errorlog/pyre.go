package errorlog

import (
	"regexp"
	"strings"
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
