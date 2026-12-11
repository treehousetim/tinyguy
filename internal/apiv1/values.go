package apiv1

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// The helper's answers are decoded JSON (map[string]any, numbers as json.Number; the
// objects inside an answer are *pyjson.Ordered, in the helper's key order, and in a test's
// fake map[string]any); these are the Python's dict.get, `x or y`, int() and bool() on them.

// get is m.get(k) (nil when m is nil or k isn't there).
func get(m map[string]any, k string) any {
	if m == nil {
		return nil
	}
	return m[k]
}

// getOr is m.get(k, def): def only when k isn't there (a JSON null stays nil).
func getOr(m map[string]any, k string, def any) any {
	if m == nil {
		return def
	}
	if v, ok := m[k]; ok {
		return v
	}
	return def
}

// or is Python's `a or b or ...`: the first truthy value, else the last.
func or(vals ...any) any {
	for _, v := range vals {
		if pystr.Truthy(v) {
			return v
		}
	}
	if len(vals) == 0 {
		return nil
	}
	return vals[len(vals)-1]
}

// asMap is `(x or {})` for a value used as a dict.
func asMap(v any) map[string]any {
	switch x := v.(type) {
	case map[string]any:
		return x
	case *pyjson.Ordered:
		m := map[string]any{}
		for _, k := range x.Keys() {
			m[k], _ = x.Get(k)
		}
		return m
	}
	return map[string]any{}
}

// asList is `(x or [])` for a value used as a list.
func asList(v any) []any {
	if x, ok := v.([]any); ok {
		return x
	}
	return nil
}

// str is Python's str() of a decoded value.
func str(v any) string { return pystr.Str(v) }

// pyError is a Python exception a handler would have raised (a ValueError from int()):
// the guard answers it as an internal error naming its kind.
type pyError struct{ kind, msg string }

func (e *pyError) Error() string    { return e.msg }
func (e *pyError) TypeName() string { return e.kind }

// key is the Python's d[k] on a helper's answer: a missing key is a KeyError (the guard's
// 500), never a quiet "" that would carry on as an empty login or name.
func key(m map[string]any, k string) any {
	v, ok := m[k]
	if !ok {
		panic(&pyError{"KeyError", pystr.Repr(k)})
	}
	return v
}

// pyInt is Python's int(x) of a decoded value; a value int() refuses panics with a
// ValueError / TypeError, answered as the Python's 500 would be.
func pyInt(v any) int64 {
	switch x := v.(type) {
	case nil:
		panic(&pyError{"TypeError", "int() argument must be a string, a bytes-like object or a real number, not 'NoneType'"})
	case bool:
		if x {
			return 1
		}
		return 0
	case int:
		return int64(x)
	case int64:
		return x
	case float64:
		return int64(math.Trunc(x))
	case json.Number:
		if n, err := strconv.ParseInt(x.String(), 10, 64); err == nil {
			return n
		}
		if f, err := x.Float64(); err == nil {
			return int64(math.Trunc(f))
		}
	case string:
		s := strings.ReplaceAll(pystr.Strip(x), "_", "")
		if n, err := strconv.ParseInt(strings.TrimPrefix(s, "+"), 10, 64); err == nil {
			return n
		}
		panic(&pyError{"ValueError", fmt.Sprintf("invalid literal for int() with base 10: %s", pystr.Repr(x))})
	}
	panic(&pyError{"TypeError", fmt.Sprintf("int() argument must be a string or a number, not %T", v)})
}

// isInt is Python's isinstance(x, int) and not bool, for a decoded JSON value: a whole
// JSON number written without a fraction or exponent (3.0 is a float in Python).
func isInt(v any) bool {
	switch x := v.(type) {
	case int, int64:
		return true
	case json.Number:
		_, err := strconv.ParseInt(x.String(), 10, 64)
		if err == nil {
			return true
		}
		// Python's int has no size limit: digits too long for int64 are still an int.
		s := strings.TrimPrefix(x.String(), "-")
		return s != "" && strings.Trim(s, "0123456789") == ""
	}
	return false
}

// intOf is the value of a decoded value isInt accepted.
func intOf(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case json.Number:
		n, err := strconv.ParseInt(x.String(), 10, 64)
		return n, err == nil
	}
	return 0, false
}

// isList is isinstance(x, list) for a value a handler returned: any slice.
func isList(v any) bool {
	if v == nil {
		return false
	}
	k := reflect.TypeOf(v).Kind()
	return k == reflect.Slice || k == reflect.Array
}

// unquote is urllib.parse.unquote: %XX sequences become bytes (an invalid one stays as
// it is), read as UTF-8 with U+FFFD for what isn't.
func unquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b []byte
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && ishex(s[i+1]) && ishex(s[i+2]) {
			n, _ := strconv.ParseUint(s[i+1:i+3], 16, 8)
			b = append(b, byte(n))
			i += 2
			continue
		}
		b = append(b, s[i])
	}
	if utf8.Valid(b) {
		return string(b)
	}
	return strings.ToValidUTF8(string(b), "�")
}

func ishex(c byte) bool {
	return ('0' <= c && c <= '9') || ('a' <= c && c <= 'f') || ('A' <= c && c <= 'F')
}

// parseQS is {k: v[-1] for k, v in parse_qs(q, keep_blank_values=True).items()}.
func parseQS(q string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(q, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		k = unquote(strings.ReplaceAll(k, "+", " "))
		v = unquote(strings.ReplaceAll(v, "+", " "))
		out[k] = v
	}
	return out
}

// ordered is a handler's answer as an Ordered (a map's keys sorted: Go keeps no order).
func ordered(v any) *pyjson.Ordered {
	switch x := v.(type) {
	case nil:
		return pyjson.NewOrdered()
	case *pyjson.Ordered:
		o := pyjson.NewOrdered()
		for _, k := range x.Keys() {
			val, _ := x.Get(k)
			o.Set(k, val)
		}
		return o
	case map[string]any:
		return sortedOrdered(x)
	}
	// Anything else (a struct): through JSON.
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		panic(&pyError{"TypeError", "the answer isn't a dict"})
	}
	return sortedOrdered(m)
}

func sortedOrdered(m map[string]any) *pyjson.Ordered {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	o := pyjson.NewOrdered()
	for _, k := range keys {
		o.Set(k, m[k])
	}
	return o
}

// without is {k: v for k, v in m.items() if k not in drop}.
func without(m map[string]any, drop ...string) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		skip := false
		for _, d := range drop {
			if k == d {
				skip = true
			}
		}
		if !skip {
			out[k] = v
		}
	}
	return out
}

// keysOf is a dict's keys in its order: an Ordered's own, a map's sorted (Go keeps none).
func keysOf(v any) []string {
	switch x := v.(type) {
	case *pyjson.Ordered:
		return x.Keys()
	case map[string]any:
		return sortedOrdered(x).Keys()
	}
	return nil
}

// withoutKeys is {k: v for k, v in d.items() if k not in drop}, keeping d's order.
func withoutKeys(v any, drop ...string) *pyjson.Ordered {
	m := asMap(v)
	out := pyjson.NewOrdered()
	for _, k := range keysOf(v) {
		skip := false
		for _, d := range drop {
			if k == d {
				skip = true
			}
		}
		if !skip {
			out.Set(k, m[k])
		}
	}
	return out
}
