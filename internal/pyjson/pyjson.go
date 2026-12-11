// Package pyjson writes JSON the way Python's json.dumps does, so files and answers the Go
// port writes read the same as the ones the Python release wrote (a machine can roll back
// to the previous release, and people read these files).
//
// Dumps(v, Options{}) is json.dumps(v): separators ", " and ": ", every character outside
// ASCII escaped (\uXXXX, surrogate pairs above the BMP). Options.Indent is indent=N (then
// the item separator is "," at line ends, as Python does); EnsureASCII false is
// ensure_ascii=False. Key order: a struct's fields in declaration order, a map's keys
// sorted (Go has no insertion order), an Ordered value's keys as given. Use a struct or
// Ordered wherever Python's order shows in a file.
package pyjson

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Options mirror json.dumps's keyword arguments.
type Options struct {
	Indent   int  // 0: one line (json.dumps default); N: indent=N
	ASCII    bool // ensure_ascii=True (Python's default) when set
	SortKeys bool // sort_keys=True: every object's keys sorted, Ordered ones too
	NoSpaces bool // separators=(",", ":")
}

// Default is json.dumps(v) with no arguments: one line, ensure_ascii=True.
var Default = Options{ASCII: true}

// Dumps returns v as Python's json.dumps would write it with these options.
func Dumps(v any, o Options) ([]byte, error) {
	raw, err := marshal(v)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var buf bytes.Buffer
	if err := writeValue(&buf, dec, o, 0); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// MustDumps is Dumps for values that always encode (maps of strings and numbers).
func MustDumps(v any, o Options) []byte {
	b, err := Dumps(v, o)
	if err != nil {
		panic(err)
	}
	return b
}

// String is Dumps(v, Default) as a string: json.dumps(v).
func String(v any) string {
	return string(MustDumps(v, Default))
}

func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// Ordered is a JSON object whose keys keep the order they were added in (a Python dict).
type Ordered struct {
	keys []string
	vals map[string]any
}

// NewOrdered makes an Ordered from key, value pairs: NewOrdered("ok", true, "note", "x").
func NewOrdered(kv ...any) *Ordered {
	o := &Ordered{vals: map[string]any{}}
	for i := 0; i+1 < len(kv); i += 2 {
		o.Set(kv[i].(string), kv[i+1])
	}
	return o
}

// Set adds or replaces a key (a replaced key keeps its place, as in a Python dict).
func (o *Ordered) Set(k string, v any) *Ordered {
	if o.vals == nil {
		o.vals = map[string]any{}
	}
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
	return o
}

// Get returns a key's value.
func (o *Ordered) Get(k string) (any, bool) {
	v, ok := o.vals[k]
	return v, ok
}

// Delete removes a key.
func (o *Ordered) Delete(k string) {
	if _, ok := o.vals[k]; !ok {
		return
	}
	delete(o.vals, k)
	for i, x := range o.keys {
		if x == k {
			o.keys = append(o.keys[:i], o.keys[i+1:]...)
			break
		}
	}
}

// Keys returns the keys in order.
func (o *Ordered) Keys() []string { return append([]string(nil), o.keys...) }

// Len is the number of keys.
func (o *Ordered) Len() int { return len(o.keys) }

// MarshalJSON writes the keys in order.
func (o *Ordered) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, _ := marshal(k)
		buf.Write(kb)
		buf.WriteByte(':')
		vb, err := marshal(o.vals[k])
		if err != nil {
			return nil, err
		}
		buf.Write(vb)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func newline(buf *bytes.Buffer, o Options, depth int) {
	if o.Indent > 0 {
		buf.WriteByte('\n')
		buf.WriteString(strings.Repeat(" ", o.Indent*depth))
	}
}

func itemSep(o Options) string {
	if o.Indent > 0 || o.NoSpaces {
		return ","
	}
	return ", "
}

func keySep(o Options) string {
	if o.NoSpaces {
		return ":"
	}
	return ": "
}

type member struct {
	key string
	val []byte
}

func writeValue(buf *bytes.Buffer, dec *json.Decoder, o Options, depth int) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			var members []member
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return err
				}
				k, _ := kt.(string)
				var vb bytes.Buffer
				if err := writeValue(&vb, dec, o, depth+1); err != nil {
					return err
				}
				members = append(members, member{k, vb.Bytes()})
			}
			if _, err := dec.Token(); err != nil { // '}'
				return err
			}
			if o.SortKeys {
				sortMembers(members)
			}
			if len(members) == 0 {
				buf.WriteString("{}")
				return nil
			}
			buf.WriteByte('{')
			for i, m := range members {
				if i > 0 {
					buf.WriteString(itemSep(o))
				}
				newline(buf, o, depth+1)
				buf.WriteString(Quote(m.key, o.ASCII))
				buf.WriteString(keySep(o))
				buf.Write(m.val)
			}
			newline(buf, o, depth)
			buf.WriteByte('}')
		case '[':
			n := 0
			var items bytes.Buffer
			for dec.More() {
				if n > 0 {
					items.WriteString(itemSep(o))
				}
				newline(&items, o, depth+1)
				if err := writeValue(&items, dec, o, depth+1); err != nil {
					return err
				}
				n++
			}
			if _, err := dec.Token(); err != nil { // ']'
				return err
			}
			if n == 0 {
				buf.WriteString("[]")
				return nil
			}
			buf.WriteByte('[')
			buf.Write(items.Bytes())
			newline(buf, o, depth)
			buf.WriteByte(']')
		}
	case string:
		buf.WriteString(Quote(t, o.ASCII))
	case json.Number:
		buf.WriteString(pyNumber(string(t)))
	case bool:
		if t {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case nil:
		buf.WriteString("null")
	default:
		return fmt.Errorf("pyjson: unexpected token %v", tok)
	}
	return nil
}

func sortMembers(m []member) {
	for i := 1; i < len(m); i++ {
		for j := i; j > 0 && m[j].key < m[j-1].key; j-- {
			m[j], m[j-1] = m[j-1], m[j]
		}
	}
}

// pyNumber keeps integers as they are and writes a float as Python's repr does: 2.0,
// 0.5, 123456789.0, 1e+16, 1.5e-07.
func pyNumber(s string) string {
	if !strings.ContainsAny(s, ".eE") {
		return s
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return s
	}
	return FloatRepr(f)
}

// FloatRepr is Python's repr(float).
func FloatRepr(f float64) string {
	a := math.Abs(f)
	switch {
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case math.IsNaN(f):
		return "NaN"
	case a == 0 || (a >= 1e-4 && a < 1e16):
		out := strconv.FormatFloat(f, 'f', -1, 64)
		if !strings.Contains(out, ".") {
			out += ".0"
		}
		return out
	default:
		return strconv.FormatFloat(f, 'e', -1, 64)
	}
}

// Quote is a JSON string as Python's json.dumps writes it: \" \\ \n \r \t \b \f, other
// control characters as \u00XX; with ascii, everything above 0x7E as \uXXXX (surrogate
// pairs above the BMP). Invalid UTF-8 becomes U+FFFD.
func Quote(s string, ascii bool) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			switch {
			case r < 0x20:
				fmt.Fprintf(&b, `\u%04x`, r)
			case ascii && r > 0x7e:
				if r > 0xffff {
					r1, r2 := utf16.EncodeRune(r)
					fmt.Fprintf(&b, `\u%04x\u%04x`, r1, r2)
				} else {
					fmt.Fprintf(&b, `\u%04x`, r)
				}
			case r == utf8.RuneError:
				if ascii {
					b.WriteString(`�`)
				} else {
					b.WriteRune(r)
				}
			default:
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// WriteLine writes json.dumps(v) and a newline (the helper socket's framing).
func WriteLine(w io.Writer, v any) error {
	b, err := Dumps(v, Default)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}
