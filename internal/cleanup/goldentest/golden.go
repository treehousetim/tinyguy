package goldentest

// The golden fixtures (testdata/golden, see its README): what the Python did, call by
// call. The tests of internal/cleanup, internal/copygit and internal/helper/copies run the
// same calls through the Go code and compare.

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/refused"
)

// GoldenError is a case's {type, message}.
type GoldenError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// Case is one recorded call.
type Case struct {
	Name   string                     `json:"name"`
	Fn     string                     `json:"fn"`
	Args   []json.RawMessage          `json:"args"`
	Kwargs map[string]json.RawMessage `json:"kwargs"`
	Setup  json.RawMessage            `json:"setup"`
	Result json.RawMessage            `json:"result"`
	Error  *GoldenError               `json:"error"`
	Note   string                     `json:"note"`
	// The rest of the case (side effects: after, files_changed, branch_after, ...).
	Extra map[string]json.RawMessage `json:"-"`
}

// Golden is one fixture file.
type Golden struct {
	Module string          `json:"module"`
	Notes  json.RawMessage `json:"notes"`
	Fakes  json.RawMessage `json:"fakes"`
	Cases  []Case          `json:"cases"`
}

// GoldenPath is testdata/golden/<rel> in this repository.
func GoldenPath(rel string) string {
	_, here, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(here), "..", "..", "..", "testdata", "golden", rel)
}

// LoadGolden reads testdata/golden/<rel>.
func LoadGolden(t *testing.T, rel string) Golden {
	t.Helper()
	b, err := os.ReadFile(GoldenPath(rel))
	if err != nil {
		t.Skipf("no golden file: %v", err)
	}
	var g struct {
		Module string            `json:"module"`
		Notes  json.RawMessage   `json:"notes"`
		Fakes  json.RawMessage   `json:"fakes"`
		Cases  []json.RawMessage `json:"cases"`
	}
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	out := Golden{Module: g.Module, Notes: g.Notes, Fakes: g.Fakes}
	for _, raw := range g.Cases {
		var c Case
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		var all map[string]json.RawMessage
		json.Unmarshal(raw, &all)
		for _, k := range []string{"name", "fn", "args", "kwargs", "setup", "result", "error", "note"} {
			delete(all, k)
		}
		c.Extra = all
		out.Cases = append(out.Cases, c)
	}
	return out
}

// Decode is raw decoded with numbers kept as json.Number.
func Decode(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		panic(err)
	}
	return v
}

// Arg decodes args[i] into p.
func (c Case) Arg(t *testing.T, i int, p any) {
	t.Helper()
	if i >= len(c.Args) {
		t.Fatalf("%s: no argument %d", c.Name, i)
	}
	dec := json.NewDecoder(bytes.NewReader(c.Args[i]))
	dec.UseNumber()
	if err := dec.Decode(p); err != nil {
		t.Fatalf("%s: argument %d: %v", c.Name, i, err)
	}
}

// Placeholders replace the recorder's placeholders with this test's paths (old, new pairs;
// the longest first is the caller's order).
type Placeholders []string

// Sub is s with the placeholders replaced by this test's values.
func (p Placeholders) Sub(s string) string {
	for i := 0; i+1 < len(p); i += 2 {
		s = strings.ReplaceAll(s, p[i], p[i+1])
	}
	return s
}

// Back is s with this test's values replaced by the placeholders.
func (p Placeholders) Back(s string) string {
	for i := 0; i+1 < len(p); i += 2 {
		if p[i+1] != "" {
			s = strings.ReplaceAll(s, p[i+1], p[i])
		}
	}
	return s
}

// Normalize is a Go value as the recorder writes it: JSON, then each string's paths back to
// placeholders.
func Normalize(v any, ph Placeholders) any {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return walk(Decode(b), ph.Back)
}

func walk(v any, f func(string) string) any {
	switch x := v.(type) {
	case string:
		return f(x)
	case []any:
		for i := range x {
			x[i] = walk(x[i], f)
		}
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			out[f(k)] = walk(e, f)
		}
		return out
	}
	return v
}

// TypeOf is the Python exception class name a Go error stands for.
func TypeOf(err error) string {
	var t interface{ TypeName() string }
	if errors.As(err, &t) {
		return t.TypeName()
	}
	if refused.Is(err) {
		return "Refused"
	}
	return "error"
}

// Compare checks a Go call's result or error against the case.
func Compare(t *testing.T, c Case, ph Placeholders, got any, err error) {
	t.Helper()
	if c.Error != nil {
		if err == nil {
			t.Fatalf("want error %s: %s; got %s", c.Error.Type, c.Error.Message, js(Normalize(got, ph)))
		}
		if tn := TypeOf(err); tn != c.Error.Type {
			t.Errorf("error type: want %s, got %s (%v)", c.Error.Type, tn, err)
		}
		if m := ph.Back(err.Error()); m != c.Error.Message {
			t.Errorf("error message:\nwant %q\ngot  %q", c.Error.Message, m)
		}
		return
	}
	if err != nil {
		t.Fatalf("want %s; got error %v", string(c.Result), err)
	}
	SameJSON(t, "result", Decode(c.Result), Normalize(got, ph))
}

// SameJSON compares two decoded JSON values (numbers compared as numbers).
func SameJSON(t *testing.T, what string, want, got any) {
	t.Helper()
	if !reflect.DeepEqual(canon(want), canon(got)) {
		t.Errorf("%s:\nwant %s\ngot  %s", what, js(want), js(got))
	}
}

func canon(v any) any {
	switch x := v.(type) {
	case json.Number:
		return x.String()
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = canon(x[i])
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			out[k] = canon(e)
		}
		return out
	}
	return v
}

func js(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
