package serve

// The repository's file: TOML read with its tables' key order (Python's tomllib gives
// dicts in the file's order, and [links], [env], [checks], [secrets], [seed_files], [pr_review] and
// [options] keep it), other hosts' x- names dropped, and the top level checked.

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// tbl is a TOML table: its keys in the file's order.
type tbl struct {
	keys []string
	m    map[string]any
}

func (t *tbl) get(k string) (any, bool) {
	if t == nil {
		return nil, false
	}
	v, ok := t.m[k]
	return v, ok
}

func (t *tbl) has(k string) bool {
	_, ok := t.get(k)
	return ok
}

func (t *tbl) set(k string, v any) {
	if _, ok := t.m[k]; !ok {
		t.keys = append(t.keys, k)
	}
	t.m[k] = v
}

func newTbl() *tbl { return &tbl{m: map[string]any{}} }

// loadsTOML is tomllib.loads: values are string, int64, float64, bool, a time, []any or
// *tbl (tables, inline tables and arrays of tables alike).
func loadsTOML(text string) (*tbl, error) {
	raw := map[string]any{}
	md, err := toml.Decode(text, &raw)
	if err != nil {
		return nil, err
	}
	// Each table's keys in the order the file defines them.
	order := map[string][]string{}
	seen := map[string]bool{}
	for _, k := range md.Keys() {
		for i := 1; i <= len(k); i++ {
			full := strings.Join(k[:i], "\x00")
			if seen[full] {
				continue
			}
			seen[full] = true
			parent := strings.Join(k[:i-1], "\x00")
			order[parent] = append(order[parent], k[i-1])
		}
	}
	return toTbl(raw, "", order), nil
}

func toTbl(m map[string]any, path string, order map[string][]string) *tbl {
	t := newTbl()
	for _, k := range order[path] {
		if v, ok := m[k]; ok {
			t.set(k, toValue(v, join(path, k), order))
		}
	}
	var rest []string
	for k := range m {
		if _, ok := t.m[k]; !ok {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	for _, k := range rest {
		t.set(k, toValue(m[k], join(path, k), order))
	}
	return t
}

func join(path, k string) string {
	if path == "" {
		return k
	}
	return path + "\x00" + k
}

func toValue(v any, path string, order map[string][]string) any {
	switch x := v.(type) {
	case map[string]any:
		return toTbl(x, path, order)
	case []map[string]any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = toTbl(e, path, order)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = toValue(e, path, order)
		}
		return out
	case int:
		return int64(x)
	default:
		return v
	}
}

// dropOtherHosts is the table without the names that start with x-, at every level
// (another host's settings: ignored, whatever their value), and those names, dotted
// (serve.x-toby-timeout; in a list's tables, errors.files[0].x-toby-tag).
func dropOtherHosts(t *tbl, at string) (*tbl, []string) {
	out := newTbl()
	dropped := []string{}
	for _, k := range t.keys {
		v := t.m[k]
		name := k
		if at != "" {
			name = at + "." + k
		}
		if strings.HasPrefix(k, "x-") {
			dropped = append(dropped, name)
			continue
		}
		switch x := v.(type) {
		case *tbl:
			sub, more := dropOtherHosts(x, name)
			out.set(k, sub)
			dropped = append(dropped, more...)
		case []any:
			anyTable := false
			for _, e := range x {
				if _, ok := e.(*tbl); ok {
					anyTable = true
				}
			}
			if !anyTable {
				out.set(k, v)
				continue
			}
			l := []any{}
			for i, e := range x {
				if et, ok := e.(*tbl); ok {
					sub, more := dropOtherHosts(et, fmt.Sprintf("%s[%d]", name, i))
					dropped = append(dropped, more...)
					e = sub
				}
				l = append(l, e)
			}
			out.set(k, l)
		default:
			out.set(k, v)
		}
	}
	return out, dropped
}

// TopKeys are the keys the file may have (docs/REPO-CONFIG.md); the tests check
// spec/schema.json has the same.
var TopKeys = []string{"spec", "serve", "links", "env", "options", "checks", "secrets", "seed_files", "errors", "pr_review"}

// ServeKeys are the [serve] table's keys: the Recipe's fields that the file sets.
var ServeKeys = []string{"kind", "dir", "up", "down", "prepare", "prepare_when", "command", "migrate", "seed", "reset",
	"compose_files", "project_name", "site_service", "proxy_host", "needs", "doppler", "notes", "health", "static"}

// OptionKeys are an [options.NAME] table's keys.
var OptionKeys = []string{"label", "type", "choices", "default", "restart", "help"}

// PRReviewKeys are the [pr_review] table's keys.
var PRReviewKeys = []string{"command", "fix", "fix_on"}

// ErrorsKeys are the [errors] table's keys.
var ErrorsKeys = []string{"files", "services", "format"}

// valueError is the Python's ValueError out of the file's parsers: the message says
// what's wrong with the file.
type valueError struct{ msg string }

func (e *valueError) Error() string { return e.msg }

func bad(format string, a ...any) error { return &valueError{fmt.Sprintf(format, a...)} }

func unknownKeys(t *tbl, known []string) []string {
	var out []string
	for _, k := range t.keys {
		if !has(known, k) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// loadFile is a .tinyguy.toml's text -> (its tables, without x- names; the x- names it
// had), or an error: it doesn't parse, it's written for a newer spec, or it has an
// unknown top-level key. The tables themselves are checked by parse, parseLinks,
// parseEnv, parseChecks, parseSecrets and DeclaredOptions.
func loadFile(text string) (*tbl, []string, error) {
	doc, err := loadsTOML(text)
	if err != nil {
		// Go's TOML reader words its errors its own way (Python's tomllib: "Expected ...
		// (at line 1, column 7)").
		return nil, nil, bad("doesn't parse: %s", strings.TrimPrefix(err.Error(), "toml: "))
	}
	doc, ignored := dropOtherHosts(doc, "")
	if spec, ok := doc.get("spec"); ok {
		n, isInt := spec.(int64)
		if !isInt || n < 1 {
			return nil, nil, bad("spec must be a whole number, 1 or higher")
		}
		if n > Spec {
			return nil, nil, bad("written for spec %d; this Tiny Guy reads up to spec %d (upgrade Tiny Guy)", n, Spec)
		}
	}
	if unknown := unknownKeys(doc, TopKeys); len(unknown) > 0 {
		return nil, nil, bad("unknown key(s) at the top level: %s", strings.Join(unknown, ", "))
	}
	if v, ok := doc.get("seed_files"); ok {
		if _, isT := v.(*tbl); !isT {
			return nil, nil, bad(`[seed_files] must be a table of "name" = "description"`)
		}
	}
	for _, k := range []string{"serve", "links", "env", "options", "checks", "errors", "pr_review"} {
		if v, ok := doc.get(k); ok {
			if _, isT := v.(*tbl); !isT {
				return nil, nil, bad("%s must be a table ([%s])", k, k)
			}
		}
	}
	return doc, ignored, nil
}

func isValueError(err error) bool {
	var v *valueError
	return errors.As(err, &v)
}
