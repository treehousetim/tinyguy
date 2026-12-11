package helperclient

// json.loads(bytes) as provision.request does it: the same values (numbers as json.Number,
// objects as maps or, for the API, as *pyjson.Ordered so the helper's key order reaches
// the caller), and for a bad answer the same ValueError text (a UnicodeDecodeError or a
// JSONDecodeError), since the API shows it: "The account helper didn't answer: <error>".
// Python 3.13's decoder (Debian 13's): its C scanner's messages and positions.

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/treehousetim/tinyguy/internal/pyjson"
)

// ValueError is a bad answer: the text Python's json.loads raises for it.
type ValueError struct{ Msg string }

func (e *ValueError) Error() string { return e.Msg }

// utf8Check is bytes.decode("utf-8") (with "surrogatepass", as json.loads uses: an encoded
// surrogate passes): nil, or the UnicodeDecodeError's text.
func utf8Check(b []byte) error {
	for i := 0; i < len(b); {
		c := b[i]
		if c < 0x80 {
			i++
			continue
		}
		need, lo, hi := 0, byte(0x80), byte(0xBF)
		switch {
		case c >= 0xC2 && c <= 0xDF:
			need = 1
		case c == 0xE0:
			need, lo = 2, 0xA0
		case c >= 0xE1 && c <= 0xEF:
			need = 2
		case c == 0xF0:
			need, lo = 3, 0x90
		case c >= 0xF1 && c <= 0xF3:
			need = 3
		case c == 0xF4:
			need, hi = 3, 0x8F
		default:
			return &ValueError{fmt.Sprintf("'utf-8' codec can't decode byte 0x%02x in position %d: invalid start byte", c, i)}
		}
		k := 1
		for ; k <= need; k++ {
			if i+k >= len(b) {
				return decodeErr(b, i, k, "unexpected end of data")
			}
			x := b[i+k]
			l, h := byte(0x80), byte(0xBF)
			if k == 1 {
				l, h = lo, hi
			}
			if x < l || x > h {
				return decodeErr(b, i, k, "invalid continuation byte")
			}
		}
		i += need + 1
	}
	return nil
}

func decodeErr(b []byte, start, n int, reason string) error {
	if n == 1 {
		return &ValueError{fmt.Sprintf("'utf-8' codec can't decode byte 0x%02x in position %d: %s", b[start], start, reason)}
	}
	return &ValueError{fmt.Sprintf("'utf-8' codec can't decode bytes in position %d-%d: %s", start, start+n-1, reason)}
}

// pyLoads is json.loads(b): objects are *pyjson.Ordered when ordered, else map[string]any.
func pyLoads(b []byte, ordered bool) (any, error) {
	// detect_encoding: a UTF-8 byte order mark is read past (utf-8-sig).
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		b = b[3:]
	}
	if err := utf8Check(b); err != nil {
		return nil, err
	}
	p := &parser{s: []rune(string(b)), ordered: ordered}
	i := p.ws(0)
	v, end, ok := p.value(i)
	if p.err != nil {
		return nil, p.err
	}
	if !ok {
		return nil, p.fail("Expecting value", i)
	}
	if end = p.ws(end); end != len(p.s) {
		return nil, p.fail("Extra data", end)
	}
	return v, nil
}

type parser struct {
	s       []rune
	ordered bool
	err     error
}

// fail is JSONDecodeError's text: "<msg>: line L column C (char N)".
func (p *parser) fail(msg string, pos int) error {
	line, last := 1, -1
	for i := 0; i < pos && i < len(p.s); i++ {
		if p.s[i] == '\n' {
			line++
			last = i
		}
	}
	p.err = &ValueError{fmt.Sprintf("%s: line %d column %d (char %d)", msg, line, pos-last, pos)}
	return p.err
}

func (p *parser) ws(i int) int {
	for i < len(p.s) && (p.s[i] == ' ' || p.s[i] == '\t' || p.s[i] == '\n' || p.s[i] == '\r') {
		i++
	}
	return i
}

func (p *parser) lit(i int, word string) bool {
	w := []rune(word)
	if i+len(w) > len(p.s) {
		return false
	}
	for k, r := range w {
		if p.s[i+k] != r {
			return false
		}
	}
	return true
}

// value is scan_once: (value, end, true), or false for StopIteration (the caller says
// "Expecting value" where it was); p.err is set for any other error.
func (p *parser) value(i int) (any, int, bool) {
	if i >= len(p.s) {
		return nil, i, false
	}
	switch c := p.s[i]; {
	case c == '"':
		s, end := p.str(i + 1)
		return s, end, p.err == nil
	case c == '{':
		return p.object(i + 1)
	case c == '[':
		return p.array(i + 1)
	case c == 'n' && p.lit(i, "null"):
		return nil, i + 4, true
	case c == 't' && p.lit(i, "true"):
		return true, i + 4, true
	case c == 'f' && p.lit(i, "false"):
		return false, i + 5, true
	case c == 'N' && p.lit(i, "NaN"):
		return math.NaN(), i + 3, true
	case c == 'I' && p.lit(i, "Infinity"):
		return math.Inf(1), i + 8, true
	case c == '-' && p.lit(i, "-Infinity"):
		return math.Inf(-1), i + 9, true
	}
	return p.number(i)
}

func digit(r rune) bool { return r >= '0' && r <= '9' }

func (p *parser) number(start int) (any, int, bool) {
	i := start
	if i < len(p.s) && p.s[i] == '-' {
		i++
	}
	switch {
	case i < len(p.s) && p.s[i] >= '1' && p.s[i] <= '9':
		for i < len(p.s) && digit(p.s[i]) {
			i++
		}
	case i < len(p.s) && p.s[i] == '0':
		i++
	default:
		return nil, start, false
	}
	if i+1 < len(p.s) && p.s[i] == '.' && digit(p.s[i+1]) {
		i += 2
		for i < len(p.s) && digit(p.s[i]) {
			i++
		}
	}
	if i < len(p.s) && (p.s[i] == 'e' || p.s[i] == 'E') {
		j := i + 1
		if j < len(p.s) && (p.s[j] == '+' || p.s[j] == '-') {
			j++
		}
		if j < len(p.s) && digit(p.s[j]) {
			for j < len(p.s) && digit(p.s[j]) {
				j++
			}
			i = j
		}
	}
	return json.Number(string(p.s[start:i])), i, true
}

// str is scanstring from just after the opening quote: (text, the index after the closing one).
func (p *parser) str(i int) (string, int) {
	begin := i - 1
	var b strings.Builder
	for {
		if i >= len(p.s) {
			p.fail("Unterminated string starting at", begin)
			return "", i
		}
		c := p.s[i]
		if c == '"' {
			return b.String(), i + 1
		}
		if c < 0x20 {
			p.fail("Invalid control character at", i)
			return "", i
		}
		if c != '\\' {
			b.WriteRune(c)
			i++
			continue
		}
		i++
		if i >= len(p.s) {
			p.fail("Unterminated string starting at", begin)
			return "", i
		}
		c = p.s[i]
		if c != 'u' {
			esc := map[rune]rune{'"': '"', '\\': '\\', '/': '/', 'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t'}
			r, ok := esc[c]
			if !ok {
				p.fail("Invalid \\escape", i-1)
				return "", i
			}
			b.WriteRune(r)
			i++
			continue
		}
		u, ok := p.hex4(i + 1)
		if !ok {
			p.fail("Invalid \\uXXXX escape", i)
			return "", i
		}
		i += 5
		r := rune(u)
		if r >= 0xD800 && r < 0xDC00 && i+6 < len(p.s) && p.s[i] == '\\' && p.s[i+1] == 'u' {
			if u2, ok := p.hex4(i + 2); ok {
				if r2 := rune(u2); r2 >= 0xDC00 && r2 <= 0xDFFF {
					r = utf16.DecodeRune(r, r2)
					i += 6
				}
			} else {
				p.fail("Invalid \\uXXXX escape", i+1)
				return "", i
			}
		}
		// A lone surrogate has no UTF-8 form: Go's own decoder's U+FFFD.
		b.WriteRune(r)
	}
}

func (p *parser) hex4(i int) (uint64, bool) {
	// The C scanner wants room for the closing quote too: "\u1234 at the very end is an
	// invalid escape, not an unterminated string.
	if i+4 >= len(p.s) {
		return 0, false
	}
	n, err := strconv.ParseUint(string(p.s[i:i+4]), 16, 32)
	return n, err == nil
}

func (p *parser) object(i int) (any, int, bool) {
	var o *pyjson.Ordered
	var m map[string]any
	if p.ordered {
		o = pyjson.NewOrdered()
	} else {
		m = map[string]any{}
	}
	set := func(k string, v any) {
		if o != nil {
			o.Set(k, v)
		} else {
			m[k] = v
		}
	}
	result := func() any {
		if o != nil {
			return o
		}
		return m
	}
	i = p.ws(i)
	if i < len(p.s) && p.s[i] == '}' {
		return result(), i + 1, true
	}
	for {
		if i >= len(p.s) || p.s[i] != '"' {
			p.fail("Expecting property name enclosed in double quotes", i)
			return nil, i, true
		}
		k, end := p.str(i + 1)
		if p.err != nil {
			return nil, end, true
		}
		i = p.ws(end)
		if i >= len(p.s) || p.s[i] != ':' {
			p.fail("Expecting ':' delimiter", i)
			return nil, i, true
		}
		i = p.ws(i + 1)
		v, end, ok := p.value(i)
		if p.err != nil {
			return nil, end, true
		}
		if !ok {
			p.fail("Expecting value", i)
			return nil, i, true
		}
		set(k, v)
		i = p.ws(end)
		if i < len(p.s) && p.s[i] == '}' {
			return result(), i + 1, true
		}
		if i >= len(p.s) || p.s[i] != ',' {
			p.fail("Expecting ',' delimiter", i)
			return nil, i, true
		}
		comma := i
		i = p.ws(i + 1)
		if i < len(p.s) && p.s[i] == '}' {
			p.fail("Illegal trailing comma before end of object", comma)
			return nil, i, true
		}
	}
}

func (p *parser) array(i int) (any, int, bool) {
	out := []any{}
	i = p.ws(i)
	if i < len(p.s) && p.s[i] == ']' {
		return out, i + 1, true
	}
	for {
		v, end, ok := p.value(i)
		if p.err != nil {
			return nil, end, true
		}
		if !ok {
			p.fail("Expecting value", i)
			return nil, i, true
		}
		out = append(out, v)
		i = p.ws(end)
		if i < len(p.s) && p.s[i] == ']' {
			return out, i + 1, true
		}
		if i >= len(p.s) || p.s[i] != ',' {
			p.fail("Expecting ',' delimiter", i)
			return nil, i, true
		}
		comma := i
		i = p.ws(i + 1)
		if i < len(p.s) && p.s[i] == ']' {
			p.fail("Illegal trailing comma before end of array", comma)
			return nil, i, true
		}
	}
}
