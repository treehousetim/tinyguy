package github

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pwd"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// The name rules this section (and the Doppler and secrets sections) check requests with.
var (
	// RepoRE is REPO_RE: owner/name, as GitHub allows them.
	RepoRE = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}/[A-Za-z0-9._-]{1,100}$`)
	// TokenRE is TOKEN_RE: a GitHub token (fine-grained, or a classic one).
	TokenRE = regexp.MustCompile(`^(github_pat_[A-Za-z0-9_]{20,255}|gh[pousr]_[A-Za-z0-9]{20,255})$`)
	// TidRE is GH_TID_RE: a GitHub token's id, the first 12 of its SHA-256.
	TidRE = regexp.MustCompile(`^[0-9a-f]{12}$`)
	// NameRE is NAME_RE: a display name, one line.
	NameRE = regexp.MustCompile(`^[^\x00-\x1f<>]{1,80}$`)
)

// ValidName is a token's name rule (GitHub and Doppler tokens alike): NameRE, at most 60
// characters.
func ValidName(name string) bool {
	return NameRE.MatchString(name) && pystr.Len(name) <= 60
}

// DevGroup is DEV_GROUP: everyone with an account; shared project history later.
const DevGroup = "dev"

// Test seams: the clock and chown (tests aren't root).
var (
	Now   = time.Now
	Chown = os.Chown
)

// DevGID is the dev group's id.
func DevGID() (int, error) {
	g, err := pwd.GroupByName(DevGroup)
	if err != nil {
		return 0, err
	}
	return g.GID, nil
}

// LastLine is (stderr.strip().splitlines() or ["?"])[-1][:200]: the last line a command
// wrote, for a refusal.
func LastLine(stderr string) string {
	ls := pystr.SplitLines(pystr.Strip(stderr), false)
	if len(ls) == 0 {
		return "?"
	}
	return pystr.Head(ls[len(ls)-1], 200)
}

// Num is a decoded JSON number as a float (0 for anything else): the sort keys
// (t.get("added", 0)).
func Num(v any) float64 {
	switch x := v.(type) {
	case json.Number:
		f, _ := x.Float64()
		return f
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	}
	return 0
}

// Strs is the strings of a decoded JSON list (t.get("repos", [])).
func Strs(v any) []string {
	out := []string{}
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
	case []string:
		out = append(out, x...)
	}
	return out
}

// Str is a decoded value as a string when it is one ("" otherwise).
func Str(v any) string {
	s, _ := v.(string)
	return s
}

// Map is a decoded value as an object when it is one (nil otherwise).
func Map(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// ReprList is repr() of a list of strings: ['O/api'].
func ReprList(xs []string) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = pystr.Repr(x)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// ObjectKeys is a JSON object's keys in the order written (a Python dict's order, which
// Go's maps lose); nil when raw isn't an object.
func ObjectKeys(raw []byte) []string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	keys := []string{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return keys
		}
		k, _ := t.(string)
		keys = append(keys, k)
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return keys
		}
	}
	return keys
}

// SortedKeys is a map's keys, sorted (the order the Go port walks a dict in where the
// Python walked insertion order).
func SortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// SortedByAdded is a dict of tokens' ids, ordered by each one's "added" (oldest first; the
// same time: by id).
func SortedByAdded(d map[string]any, field string) []string {
	ids := SortedKeys(d)
	sort.SliceStable(ids, func(i, j int) bool { return Num(Map(d[ids[i]])[field]) < Num(Map(d[ids[j]])[field]) })
	return ids
}

// IsAsUserError reports whether err is run_as's AsUserError (person.Error): the cases the
// Python catches and logs.
func IsAsUserError(err error) bool {
	var pe *person.Error
	return errors.As(err, &pe)
}

// RemoveMissingOK is unlink(missing_ok=True).
func RemoveMissingOK(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Dumps1 is json.dumps(v, indent=1) (sortKeys: and sort_keys=True).
func Dumps1(v any, sortKeys bool) string {
	return string(pyjson.MustDumps(v, pyjson.Options{Indent: 1, ASCII: true, SortKeys: sortKeys}))
}
