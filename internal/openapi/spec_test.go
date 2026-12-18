package openapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/treehousetim/tinyguy/internal/config"
)

// The .tinyguy.toml spec's machine-readable files (spec/), the parts that stand on their
// own (tests/test_spec.py): spec/schema.json's shape, and spec/errors-report.schema.json on
// its examples. The comparisons of spec/schema.json's keys with the parser's are
// internal/serve's tests.

var specDir = filepath.Join(config.RepoRoot, "spec")

func loadJSON(t *testing.T, name string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(specDir, name))
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v map[string]any
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSchemaDraft(t *testing.T) {
	s := loadJSON(t, "schema.json")
	if s["$schema"] != "https://json-schema.org/draft/2020-12/schema" {
		t.Errorf("$schema %v", s["$schema"])
	}
}

func TestSchemaXNamesAtEveryLevel(t *testing.T) {
	s := loadJSON(t, "schema.json")
	tables := []map[string]any{s}
	defs := s["$defs"].(map[string]any)
	names := make([]string, 0, len(defs))
	for k := range defs {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if n, _ := defs[k].(map[string]any); n != nil && n["type"] == "object" {
			tables = append(tables, n)
		}
	}
	// the top level, serve, links, seed_files, env, options, an option, checks, a check,
	// secrets, errors, an error file, an error service, pr_review
	if len(tables) != 14 {
		t.Fatalf("%d tables", len(tables))
	}
	for _, tb := range tables {
		pp, _ := tb["patternProperties"].(map[string]any)
		if _, ok := pp["^x-"]; !ok {
			t.Errorf("%.30v: no ^x-", tb["description"])
		}
		if tb["additionalProperties"] != false {
			t.Errorf("%.30v: additionalProperties", tb["description"])
		}
	}
}

// ---------------------------------------------------------------- errors-report.schema.json

// The body an app sends to ERRORS_URL, on its examples (spec/errors-report-examples/),
// with a validator for the keywords the schema uses.

var reportKeywords = map[string]bool{"$schema": true, "$id": true, "$defs": true, "$ref": true, "title": true,
	"description": true, "type": true, "required": true, "properties": true, "items": true, "enum": true,
	"maxItems": true, "minLength": true, "minimum": true, "pattern": true}

func isInteger(v any) bool {
	n, ok := v.(json.Number)
	return ok && !strings.ContainsAny(string(n), ".eE")
}

func typeOK(t string, v any) bool {
	switch t {
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "string":
		_, ok := v.(string)
		return ok
	case "integer":
		return isInteger(v)
	}
	return false
}

func number(v any) int64 {
	var n int64
	fmt.Sscan(string(v.(json.Number)), &n)
	return n
}

func join(at, k string) string { return strings.TrimLeft(at+"."+k, ".") }

// check is the places where value doesn't fit node: ["errors[0].level", ...].
func check(schema map[string]any, value any, node map[string]any, at string) []string {
	if ref, ok := node["$ref"].(string); ok {
		return check(schema, value, schema["$defs"].(map[string]any)[strings.TrimPrefix(ref, "#/$defs/")].(map[string]any), at)
	}
	if ty, ok := node["type"].(string); ok && !typeOK(ty, value) {
		return []string{at}
	}
	if enum, ok := node["enum"].([]any); ok {
		in := false
		for _, e := range enum {
			in = in || reflect.DeepEqual(e, value)
		}
		if !in {
			return []string{at}
		}
	}
	if s, ok := value.(string); ok {
		minLen := int64(0)
		if m, ok := node["minLength"]; ok {
			minLen = number(m)
		}
		if int64(utf8.RuneCountInString(s)) < minLen {
			return []string{at}
		}
		if p, ok := node["pattern"].(string); ok && !regexp.MustCompile(p).MatchString(s) {
			return []string{at}
		}
	}
	if isInteger(value) {
		if m, ok := node["minimum"]; ok && number(value) < number(m) {
			return []string{at}
		}
	}
	var out []string
	if l, ok := value.([]any); ok {
		if m, ok := node["maxItems"]; ok && int64(len(l)) > number(m) {
			out = append(out, at)
		}
		items, _ := node["items"].(map[string]any)
		for i, v := range l {
			out = append(out, check(schema, v, items, fmt.Sprintf("%s[%d]", at, i))...)
		}
	}
	if m, ok := value.(map[string]any); ok {
		req, _ := node["required"].([]any)
		for _, k := range req {
			if _, has := m[k.(string)]; !has {
				out = append(out, join(at, k.(string)))
			}
		}
		props, _ := node["properties"].(map[string]any)
		for k, sub := range props {
			if v, has := m[k]; has {
				out = append(out, check(schema, v, sub.(map[string]any), join(at, k))...)
			}
		}
	}
	return out
}

func sorted(xs []string) []string {
	out := append([]string{}, xs...)
	sort.Strings(out)
	return out
}

func keySet(m any) []string {
	var out []string
	for k := range m.(map[string]any) {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestReportValidatorKnowsEveryKeyword(t *testing.T) {
	schema := loadJSON(t, "errors-report.schema.json")
	var walk func(node any)
	walk = func(node any) {
		m, ok := node.(map[string]any)
		if !ok {
			return
		}
		for k, v := range m {
			if k == "properties" || k == "$defs" {
				for _, sub := range v.(map[string]any) {
					walk(sub)
				}
				continue
			}
			if !reportKeywords[k] {
				t.Errorf("keyword %s", k)
			}
			walk(v)
		}
	}
	walk(schema)
	if schema["$schema"] != "https://json-schema.org/draft/2020-12/schema" {
		t.Errorf("$schema %v", schema["$schema"])
	}
}

func TestReportFields(t *testing.T) {
	schema := loadJSON(t, "errors-report.schema.json")
	defs := schema["$defs"].(map[string]any)
	report := defs["report"].(map[string]any)
	if got := fmt.Sprint(report["required"]); got != "[event_id occurred_at level message]" {
		t.Errorf("required %s", got)
	}
	if got := keySet(report["properties"]); !reflect.DeepEqual(got, sorted([]string{"event_id", "occurred_at", "level",
		"message", "kind", "file", "line", "trace", "previous", "source", "request", "user", "context"})) {
		t.Errorf("properties %v", got)
	}
	props := report["properties"].(map[string]any)
	if got := fmt.Sprint(props["level"].(map[string]any)["enum"]); got != "[fatal error warning notice]" {
		t.Errorf("level %s", got)
	}
	if got := fmt.Sprint(props["source"].(map[string]any)["enum"]); got != "[server cli browser]" {
		t.Errorf("source %s", got)
	}
	if got := keySet(defs["frame"].(map[string]any)["properties"]); !reflect.DeepEqual(got, sorted([]string{"file", "line", "function", "class"})) {
		t.Errorf("frame %v", got)
	}
	if got := keySet(defs["previous"].(map[string]any)["properties"]); !reflect.DeepEqual(got, sorted([]string{"kind", "message", "file", "line", "trace"})) {
		t.Errorf("previous %v", got)
	}
	if got := schema["properties"].(map[string]any)["errors"].(map[string]any)["maxItems"]; got != json.Number("50") {
		t.Errorf("maxItems %v", got)
	}
	b, _ := os.ReadFile(filepath.Join(specDir, "errors-report.schema.json"))
	if strings.Contains(string(b), "additionalProperties") { // a host ignores fields it doesn't know
		t.Error("additionalProperties")
	}
}

func example(t *testing.T, name string) map[string]any {
	return loadJSON(t, filepath.Join("errors-report-examples", name))
}

func TestReportValidExample(t *testing.T) {
	schema := loadJSON(t, "errors-report.schema.json")
	body := example(t, "valid.json")
	if got := check(schema, body, schema, ""); len(got) != 0 {
		t.Errorf("%v", got)
	}
	b, _ := json.Marshal(body)
	if len(b) >= 1_000_000 {
		t.Error("too big")
	}
	if _, ok := body["errors"].([]any)[0].(map[string]any)["release"]; !ok { // a field the schema doesn't name
		t.Error("release")
	}
}

func TestReportInvalidExample(t *testing.T) {
	schema := loadJSON(t, "errors-report.schema.json")
	got := sorted(check(schema, example(t, "invalid.json"), schema, ""))
	want := []string{
		"errors[0].event_id",    // missing
		"errors[0].level",       // critical isn't a level
		"errors[0].line",        // text
		"errors[0].occurred_at", // not UTC
		"errors[0].request",     // not an object
		"errors[0].source",      // not server, cli or browser
		"errors[0].trace",       // not a list
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%v", got)
	}
}

func TestReportLimits(t *testing.T) {
	schema := loadJSON(t, "errors-report.schema.json")
	report := schema["$defs"].(map[string]any)["report"].(map[string]any)
	one := example(t, "valid.json")["errors"].([]any)[1].(map[string]any)
	many := func(n int) map[string]any {
		l := make([]any, n)
		for i := range l {
			l[i] = one
		}
		return map[string]any{"errors": l}
	}
	if got := check(schema, many(50), schema, ""); len(got) != 0 {
		t.Errorf("50: %v", got)
	}
	if got := check(schema, many(51), schema, ""); !reflect.DeepEqual(got, []string{"errors"}) {
		t.Errorf("51: %v", got)
	}
	if got := check(schema, map[string]any{}, schema, ""); !reflect.DeepEqual(got, []string{"errors"}) {
		t.Errorf("empty: %v", got)
	}
	with := func(k string, v any) map[string]any {
		m := map[string]any{}
		for a, b := range one {
			m[a] = b
		}
		m[k] = v
		return m
	}
	for _, ts := range []string{"2026-12-08T20:19:36Z", "2026-12-08T20:19:36.123456Z", "2026-12-08T20:19:36+00:00"} {
		if got := check(schema, with("occurred_at", ts), report, ""); len(got) != 0 {
			t.Errorf("%s: %v", ts, got)
		}
	}
	for _, ts := range []string{"2026-12-08T14:19:36-06:00", "2026-12-08 20:19:36Z", "1796761176", ""} {
		if got := check(schema, with("occurred_at", ts), report, ""); !reflect.DeepEqual(got, []string{"occurred_at"}) {
			t.Errorf("%s: %v", ts, got)
		}
	}
	if got := check(schema, with("event_id", ""), report, ""); !reflect.DeepEqual(got, []string{"event_id"}) {
		t.Errorf("event_id: %v", got)
	}
	if got := check(schema, with("line", true), report, ""); !reflect.DeepEqual(got, []string{"line"}) {
		t.Errorf("line: %v", got)
	}
}
