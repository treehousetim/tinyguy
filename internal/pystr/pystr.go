// Package pystr has the few Python string behaviors the port must keep exactly: what
// counts as whitespace (str.isspace, regular expressions' \s on str), str.strip,
// str.splitlines, str.isprintable and slicing by characters. Go's own versions differ at
// the edges (Go's \s is ASCII only; unicode.IsSpace misses U+001C..U+001F), and the
// validation rules and file rewriting depend on them.
package pystr

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// IsSpace is Python's str.isspace for one character.
func IsSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// Strip is str.strip().
func Strip(s string) string { return strings.TrimFunc(s, IsSpace) }

// LStrip is str.lstrip().
func LStrip(s string) string { return strings.TrimLeftFunc(s, IsSpace) }

// RStrip is str.rstrip().
func RStrip(s string) string { return strings.TrimRightFunc(s, IsSpace) }

// Split is str.split() with no separator: runs of whitespace separate, none at the ends.
func Split(s string) []string { return strings.FieldsFunc(s, IsSpace) }

// HasSpace reports whether s has any whitespace character (Python's \s).
func HasSpace(s string) bool { return strings.IndexFunc(s, IsSpace) >= 0 }

// IsPrintable is str.isprintable for one character (Go's unicode.IsPrint agrees: letters,
// marks, numbers, punctuation, symbols and the ASCII space).
func IsPrintable(r rune) bool { return unicode.IsPrint(r) }

// IsLineBreak is one of the characters str.splitlines splits on.
func IsLineBreak(r rune) bool {
	switch r {
	case '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
		return true
	}
	return false
}

// SplitLines is str.splitlines(keepends): \r\n counts as one break.
func SplitLines(s string, keepends bool) []string {
	var out []string
	start := 0
	rs := []rune(s)
	i := 0
	// work in byte offsets for the result
	offs := make([]int, len(rs)+1)
	b := 0
	for k, r := range rs {
		offs[k] = b
		b += len(string(r))
	}
	offs[len(rs)] = b
	for i < len(rs) {
		r := rs[i]
		if !IsLineBreak(r) {
			i++
			continue
		}
		end := i + 1
		if r == '\r' && i+1 < len(rs) && rs[i+1] == '\n' {
			end = i + 2
		}
		if keepends {
			out = append(out, s[offs[start]:offs[end]])
		} else {
			out = append(out, s[offs[start]:offs[i]])
		}
		start, i = end, end
	}
	if start < len(rs) {
		out = append(out, s[offs[start]:])
	}
	return out
}

// Head is s[:n] counted in characters, as Python slices a str.
func Head(s string, n int) string {
	if n <= 0 {
		return ""
	}
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

// Tail is s[-n:] counted in characters.
func Tail(s string, n int) string {
	rs := []rune(s)
	if n >= len(rs) {
		return s
	}
	if n <= 0 {
		return ""
	}
	return string(rs[len(rs)-n:])
}

// Len is len(s) for a Python str: characters, not bytes.
func Len(s string) int { return len([]rune(s)) }

// Lower is str.lower() for the cases that matter here (logins, repository names).
func Lower(s string) string { return strings.ToLower(s) }

// Repr is Python's repr() of a str: single quotes unless the text has ' and no ", with
// \\, \n, \r, \t and the quote escaped, other unprintable characters as \xNN, \uNNNN or
// \UNNNNNNNN. Error messages quote values this way ({x!r}).
func Repr(s string) string {
	q := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, "\"") {
		q = '"'
	}
	var b strings.Builder
	b.WriteByte(q)
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == rune(q):
			b.WriteByte('\\')
			b.WriteByte(q)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r < 0x7f || IsPrintable(r):
			b.WriteRune(r)
		case r <= 0xff:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r <= 0xffff:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			fmt.Fprintf(&b, `\U%08x`, r)
		}
	}
	b.WriteByte(q)
	return b.String()
}

// ReprAny is repr() of a value decoded from JSON or TOML: a str as Repr, True/False/None,
// numbers as Python writes them, lists and tables in Python's notation.
func ReprAny(v any) string {
	switch x := v.(type) {
	case string:
		return Repr(x)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = ReprAny(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = Repr(k) + ": " + ReprAny(x[k])
		}
		return "{" + strings.Join(parts, ", ") + "}"
	default:
		return Str(v)
	}
}

// Str is Python's str() of a value decoded from JSON or TOML (str(x) in the Python):
// strings as they are, True/False/None, integers in decimal, floats as repr.
func Str(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1e16 {
			return strconv.FormatFloat(x, 'f', 1, 64)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	case json.Number:
		return x.String()
	case []any, map[string]any:
		return ReprAny(x)
	default:
		return fmt.Sprint(x)
	}
}

// Truthy is Python's bool(x) for a decoded value: "", 0, False, None, [] and {} are false.
func Truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return x != ""
	case bool:
		return x
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	case json.Number:
		f, _ := x.Float64()
		return f != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	case []string:
		return len(x) > 0
	default:
		return true
	}
}
