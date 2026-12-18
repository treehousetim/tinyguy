package serve

// tests/test_spec.py's parser cases: the spec's examples (spec/examples) read as their
// result files say, spec/schema.json and the parser accept the same keys, and spec and x-
// names (OtherHostsTests). Its ErrorsReportTests (the report schema alone) are the
// migrations-openapi unit's.

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/treehousetim/tinyguy/internal/errorlog"
)

var specDir = filepath.Join("..", "..", "spec")

// readExample is (the error, "" when it's read; its x- names) from the parser, for a copy
// with this file and a compose file in its top level and in its dir.
func readExample(t *testing.T, tomlFile string) (string, []string) {
	copy := t.TempDir()
	text := readFile(t, tomlFile)
	write(t, filepath.Join(copy, RecipeFile), text)
	write(t, filepath.Join(copy, "compose.yaml"), "services: {}\n")
	var raw map[string]any
	if _, err := toml.Decode(text, &raw); err == nil {
		if s, ok := raw["serve"].(map[string]any); ok {
			if folder, ok := s["dir"].(string); ok && relOK(folder) {
				write(t, filepath.Join(copy, folder, "compose.yaml"), "services: {}\n")
			}
		}
	}
	r := Detect(copy)
	_, optErr := DeclaredOptions(copy)
	var errs []string
	for _, e := range []string{r.Error, optErr} {
		if e != "" {
			errs = append(errs, e)
		}
	}
	return strings.Join(errs, "; "), r.Ignored
}

func TestSpecEveryExampleHasItsExpectedResult(t *testing.T) {
	examples, _ := filepath.Glob(filepath.Join(specDir, "examples", "*.toml"))
	sort.Strings(examples)
	if len(examples) <= 10 {
		t.Fatal(len(examples))
	}
	for _, f := range examples {
		t.Run(filepath.Base(f), func(t *testing.T) {
			var want map[string]any
			if err := json.Unmarshal([]byte(readFile(t, strings.TrimSuffix(f, ".toml")+".json")), &want); err != nil {
				t.Fatal(err)
			}
			for k := range want {
				if k != "valid" && k != "ignored" && k != "error_contains" {
					t.Fatalf("result key %s", k)
				}
			}
			err, ignored := readExample(t, f)
			if want["valid"] == true {
				if err != "" {
					t.Fatal(err)
				}
				var wi []string
				for _, x := range asList(want["ignored"]) {
					wi = append(wi, x.(string))
				}
				got := append([]string{}, ignored...)
				sort.Strings(got)
				sort.Strings(wi)
				if len(got) != len(wi) || (len(wi) > 0 && !reflect.DeepEqual(got, wi)) {
					t.Fatalf("%v != %v", got, wi)
				}
			} else {
				if err == "" {
					t.Fatal("not refused")
				}
				contains(t, err, want["error_contains"].(string))
			}
		})
	}
}

func asList(v any) []any { l, _ := v.([]any); return l }

func TestSpecEveryExampleHasAResultFile(t *testing.T) {
	stems := func(pattern string) []string {
		fs, _ := filepath.Glob(filepath.Join(specDir, "examples", pattern))
		var out []string
		for _, f := range fs {
			out = append(out, strings.TrimSuffix(filepath.Base(f), filepath.Ext(f)))
		}
		sort.Strings(out)
		return out
	}
	if a, b := stems("*.toml"), stems("*.json"); !reflect.DeepEqual(a, b) {
		t.Fatalf("%v\n%v", a, b)
	}
}

func TestSpecDocumentedFilesAreExamples(t *testing.T) {
	// Every complete file in docs/REPO-CONFIG.md (a TOML block with [serve]) is one of the examples.
	doc := readFile(t, filepath.Join("..", "..", "docs", "REPO-CONFIG.md"))
	fs, _ := filepath.Glob(filepath.Join(specDir, "examples", "*.toml"))
	var examples []map[string]any
	for _, f := range fs {
		var m map[string]any
		toml.Decode(readFile(t, f), &m)
		examples = append(examples, m)
	}
	for _, m := range regexp.MustCompile("(?s)```toml\n(.*?)```").FindAllStringSubmatch(doc, -1) {
		b := m[1]
		if !strings.Contains(b, "[serve]") {
			continue
		}
		var want map[string]any
		if _, err := toml.Decode(b, &want); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, e := range examples {
			found = found || reflect.DeepEqual(e, want)
		}
		if !found {
			t.Errorf("not an example: %s", strings.SplitN(b, "\n", 2)[0])
		}
	}
}

// ------------------------------------------------------------------ SchemaTests

type schemaT map[string]any

func loadSchema(t *testing.T) (schemaT, map[string]any) {
	var s schemaT
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(specDir, "schema.json"))), &s); err != nil {
		t.Fatal(err)
	}
	return s, s["$defs"].(map[string]any)
}

func node(v any) map[string]any { m, _ := v.(map[string]any); return m }

func keysOf(n map[string]any) []string {
	var out []string
	for k := range node(n["properties"]) {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedCopy(xs []string) []string {
	out := append([]string{}, xs...)
	sort.Strings(out)
	return out
}

func strs(v any) []string {
	var out []string
	for _, x := range asList(v) {
		out = append(out, x.(string))
	}
	return out
}

func sameSet(t *testing.T, what string, a, b []string) {
	t.Helper()
	if !reflect.DeepEqual(sortedCopy(a), sortedCopy(b)) {
		t.Errorf("%s: %v != %v", what, sortedCopy(a), sortedCopy(b))
	}
}

func setKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestSchemaDraftAndSpecVersion(t *testing.T) {
	s, _ := loadSchema(t)
	if s["$schema"] != "https://json-schema.org/draft/2020-12/schema" ||
		node(node(s["properties"])["spec"])["const"] != float64(Spec) {
		t.Fatal(s["$schema"])
	}
}

func TestSchemaKeys(t *testing.T) {
	s, defs := loadSchema(t)
	sameSet(t, "top", keysOf(s), TopKeys)
	sameSet(t, "serve", keysOf(node(defs["serve"])), ServeKeys)
	props := node(node(defs["serve"])["properties"])
	sameSet(t, "kinds", strs(node(props["kind"])["enum"]), Kinds)
	sameSet(t, "needs", strs(node(node(props["needs"])["items"])["enum"]), Needs)
	// Go's regexp has no lookahead: each of PrepareWhen is one of the pattern's alternatives.
	pw := node(props["prepare_when"])["pattern"].(string)
	for _, w := range PrepareWhen {
		if !strings.HasPrefix(pw, "^(") || !strings.Contains(pw, w+"|") {
			t.Errorf("%s not in %s", w, pw)
		}
	}
}

func TestSchemaOptions(t *testing.T) {
	_, defs := loadSchema(t)
	sameSet(t, "option", keysOf(node(defs["option"])), OptionKeys)
	sameSet(t, "types", strs(node(node(node(defs["option"])["properties"])["type"])["enum"]), []string{"bool", "choice", "text"})
	reserved := asList(node(defs["reservedName"])["anyOf"])
	if len(reserved) != 2 {
		t.Fatal(reserved)
	}
	sameSet(t, "reserved", strs(node(reserved[0])["enum"]), setKeys(ReservedOptions))
	// The prefixes, except the names that may be set (COMPOSE_PROFILES). Go's regexp has no
	// lookahead, so the pattern's text is compared, and its meaning checked in code.
	if p := node(reserved[1])["pattern"]; p != "^(PORT_|COMPOSE_(?!PROFILES$)|TINYGUY_)" {
		t.Fatal(p)
	}
	matches := func(name string) bool {
		return strings.HasPrefix(name, "PORT_") || strings.HasPrefix(name, "TINYGUY_") ||
			(strings.HasPrefix(name, "COMPOSE_") && name != "COMPOSE_PROFILES")
	}
	names := []string{"COMPOSE_PROFILES", "COMPOSE_PROFILESX", "PHP_X"}
	for _, p := range ReservedPrefixes {
		names = append(names, p+"X")
	}
	for _, name := range names {
		if matches(name) != (hasAnyPrefix(name, ReservedPrefixes) && !Unreserved[name]) {
			t.Error(name)
		}
	}
	for _, table := range []string{"env", "options", "secrets"} {
		var pats []string
		for k := range node(node(defs[table])["patternProperties"]) {
			if k != "^x-" {
				pats = append(pats, k)
			}
		}
		if !reflect.DeepEqual(pats, []string{OptionNameRE.String()}) {
			t.Errorf("%s: %v", table, pats)
		}
	}
	if got := node(defs["options"])["propertyNames"]; !reflect.DeepEqual(got,
		map[string]any{"not": map[string]any{"$ref": "#/$defs/reservedName"}}) {
		t.Fatal(got)
	}
	// options only (COMPOSE_PROFILES): [env] and [secrets] refuse them too
	sameSet(t, "optionOnly", strs(node(defs["optionOnlyName"])["enum"]), setKeys(Unreserved))
	for _, table := range []string{"env", "secrets"} {
		want := map[string]any{"not": map[string]any{"anyOf": []any{map[string]any{"$ref": "#/$defs/reservedName"},
			map[string]any{"$ref": "#/$defs/optionOnlyName"}}}}
		if got := node(defs[table])["propertyNames"]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v", table, got)
		}
	}
	for name := range Unreserved {
		if !OptionAllowed(name) || EnvNameOK(name) {
			t.Error(name)
		}
	}
	if !EnvNameOK("LOG_LEVEL") {
		t.Error("LOG_LEVEL")
	}
}

func TestSchemaChecks(t *testing.T) {
	_, defs := loadSchema(t)
	check := node(defs["check"])
	sameSet(t, "check", keysOf(check), CheckKeys)
	if !reflect.DeepEqual(check["required"], []any{"run"}) {
		t.Fatal(check["required"])
	}
	sameSet(t, "needs", strs(node(node(check["properties"])["needs"])["enum"]), CheckNeeds)
	names := node(asList(node(node(defs["checks"])["propertyNames"])["anyOf"])[0])["pattern"]
	if names != CheckNameRE.String() { // the Go pattern carries the ^ and $
		t.Fatal(names)
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(CheckNameRE.String(), "^"), "$")
	if _, ok := node(node(defs["checks"])["patternProperties"])["^(?!x-)"+inner+"$"]; !ok {
		t.Fatal(node(defs["checks"])["patternProperties"])
	}
}

func TestSchemaSeedFiles(t *testing.T) {
	// The schema's file name rule is the parser's, apart from .. (the parser's alone).
	_, defs := loadSchema(t)
	names := node(asList(node(node(defs["seed_files"])["propertyNames"])["anyOf"])[0])
	re := regexp.MustCompile(names["pattern"].(string))
	maxLen := int(names["maxLength"].(float64))
	for _, name := range []string{"accounts.sql.gz", "a", "_x", "-x", "dump-2026_12.tar", strings.Repeat("a", 255), "x-toby-bucket"} {
		if !SeedNameOK(name) || !re.MatchString(name) {
			t.Error(name)
		}
	}
	for _, name := range []string{".env", "..", "dumps/a.sql", "a b", "a+b", "", strings.Repeat("a", 256), "/etc/passwd"} {
		if SeedNameOK(name) || (re.MatchString(name) && len(name) <= maxLen) {
			t.Error(name)
		}
	}
	if SeedNameOK("a..b") {
		t.Error("a..b")
	}
}

func TestSchemaErrors(t *testing.T) {
	_, defs := loadSchema(t)
	sameSet(t, "errors", keysOf(node(defs["errors"])), ErrorsKeys)
	if got := strs(node(defs["errorFormat"])["enum"]); !reflect.DeepEqual(got, errorlog.Formats) {
		t.Fatal(got)
	}
	sameSet(t, "errorFile", keysOf(node(defs["errorFile"])), []string{"path", "format"})
	sameSet(t, "errorService", keysOf(node(defs["errorService"])), []string{"service", "format"})
	if p := node(defs["serviceName"])["pattern"]; p != ServiceNameRE.String() {
		t.Fatal(p)
	}
	reserved := strs(node(asList(node(defs["reservedName"])["anyOf"])[0])["enum"])
	for _, n := range []string{"ERRORS_URL", "ERRORS_TOKEN"} {
		if !has(reserved, n) {
			t.Error(n)
		}
	}
}

func TestSchemaPRReview(t *testing.T) {
	_, defs := loadSchema(t)
	pr := node(defs["pr_review"])
	sameSet(t, "pr_review", keysOf(pr), PRReviewKeys)
	sameSet(t, "required", strs(pr["required"]), []string{"command"})
	props := node(pr["properties"])
	sameSet(t, "fix_on", strs(node(node(props["fix_on"])["items"])["enum"]), PRFixOn)
	if node(props["fix_on"])["uniqueItems"] != true || !reflect.DeepEqual(node(pr["dependentRequired"])["fix_on"], []any{"fix"}) {
		t.Fatal(pr)
	}
	for _, k := range []string{"command", "fix"} {
		if node(props[k])["$ref"] != "#/$defs/prCommand" {
			t.Fatal(k)
		}
	}
	cmd := node(defs["prCommand"])
	if cmd["maxLength"] != float64(prLineMax) {
		t.Fatal(cmd["maxLength"])
	}
	// the pattern's name part is the parser's
	name := strings.TrimSuffix(strings.TrimPrefix(prNameRE.String(), "^"), "$")
	if p := cmd["pattern"].(string); !strings.HasPrefix(p, "^"+name+"( ") {
		t.Fatal(p)
	}
}

func TestSchemaXNamesAtEveryLevel(t *testing.T) {
	s, defs := loadSchema(t)
	tables := []map[string]any{s}
	for _, n := range defs {
		if node(n)["type"] == "object" {
			tables = append(tables, node(n))
		}
	}
	// the top level, serve, links, seed_files, env, options, an option, checks, a check,
	// secrets, errors, an error file, an error service, pr_review
	if len(tables) != 14 {
		t.Fatal(len(tables))
	}
	for _, x := range tables {
		if _, ok := node(x["patternProperties"])["^x-"]; !ok || x["additionalProperties"] != false {
			t.Error(x["description"])
		}
	}
}

// ------------------------------------------------------------------ OtherHostsTests

func hostsCopy(t *testing.T) string {
	copy := t.TempDir()
	write(t, filepath.Join(copy, "compose.yaml"), "services: {}\n")
	return copy
}

func TestOtherHostsSpec(t *testing.T) {
	copy := hostsCopy(t)
	for _, text := range []string{"", "spec = 1\n"} {
		if e := detectText(t, copy, text+"[serve]\ncommand = \"x\"\n").Error; e != "" {
			t.Fatal(e)
		}
	}
	r := detectText(t, copy, "spec = 3\n[serve]\ncommand = \"x\"\nfuture = 1\n") // the spec, not the key, is the error
	if r.Kind != "none" || r.Error != "written for spec 3; this Tiny Guy reads up to spec 1 (upgrade Tiny Guy)" {
		t.Fatalf("%q %q", r.Kind, r.Error)
	}
	if r.Source != ".tinyguy.toml: "+r.Error {
		t.Fatal(r.Source)
	}
	for _, bad := range []string{`"1"`, "0", "-1", "1.0", "true", "[1]"} {
		if e := detectText(t, copy, "spec = "+bad+"\n").Error; e != "spec must be a whole number, 1 or higher" {
			t.Errorf("%s: %q", bad, e)
		}
	}
}

func TestOtherHostsXNamesAreSkippedAtEveryLevel(t *testing.T) {
	copy := hostsCopy(t)
	r := detectText(t, copy, "[x-toby]\na = 1\n[x-toby.env]\nB = \"2\"\n"+
		"[serve]\ncommand = \"x\"\nx-toby-timeout = 900\n"+
		"[links]\n\"/\" = \"Home\"\nx-toby-pin = \"/\"\n"+
		"[env]\nA = \"b\"\nx-toby-ref = { vault = \"x\" }\n")
	if r.Error != "" || r.Kind != "command" || !reflect.DeepEqual(r.Links, [][]string{{"/", "Home"}}) ||
		!reflect.DeepEqual(r.Env.Keys, []string{"A"}) || r.Env.M["A"] != "b" {
		t.Fatalf("%+v", r)
	}
	if !reflect.DeepEqual(r.Ignored, []string{"x-toby", "serve.x-toby-timeout", "links.x-toby-pin", "env.x-toby-ref"}) {
		t.Fatal(r.Ignored)
	}
	var d map[string]any
	json.Unmarshal([]byte(dumps(Describe(copy))), &d)
	if !reflect.DeepEqual(strs(d["ignored"]), r.Ignored) || strings.Contains(d["toml"].(string), "x-") {
		t.Fatal(d)
	}
}

func TestOtherHostsXNamesInOptions(t *testing.T) {
	copy := hostsCopy(t)
	write(t, filepath.Join(copy, RecipeFile), "[options.A]\nchoices = [\"1\", \"2\"]\ndefault = \"1\"\nx-toby-hidden = true\n"+
		"[options.x-toby-region]\nlabel = \"Region\"\n")
	opts, err := DeclaredOptions(copy)
	if !reflect.DeepEqual(sortedCopy(opts.Names()), []string{"A"}) || err != "" {
		t.Fatal(opts.Names(), err)
	}
	if ig := Detect(copy).Ignored; !reflect.DeepEqual(ig, []string{"options.A.x-toby-hidden", "options.x-toby-region"}) {
		t.Fatal(ig)
	}
}

func TestOtherHostsOtherUnknownNamesAreErrors(t *testing.T) {
	copy := hostsCopy(t)
	for _, x := range [][2]string{
		{"[serve]\ncommand = \"x\"\nX-toby = 1\n", "X-toby"}, // x- is lowercase
		{"[serve]\ncommand = \"x\"\ntoby-timeout = 1\n", "toby-timeout"},
		{"[tasks.test]\nrun = \"make\"\n", "tasks"}, // not a spec 1 table
		{"[checks.test]\nx-toby-timeout = 900\n", "checks.test: run is required"},
		{"serve = \"x\"\n", "serve must be a table"},
	} {
		r := detectText(t, copy, x[0])
		if r.Kind != "none" || !strings.Contains(r.Error, x[1]) {
			t.Errorf("%q: %q %q", x[0], r.Kind, r.Error)
		}
	}
	write(t, filepath.Join(copy, RecipeFile), "[options.A]\nlabel = 3\n[options.B]\nchoices = [1, 2]\n[options.C]\n")
	opts, err := DeclaredOptions(copy)
	if !reflect.DeepEqual(sortedCopy(opts.Names()), []string{"C"}) {
		t.Fatal(opts.Names())
	}
	contains(t, err, "options.A: label must be text")
	contains(t, err, "options.B: choices must be a list of text")
}

func TestOtherHostsComposeProfilesIsAnOptionOnly(t *testing.T) {
	// [env] and [secrets] refuse it as they do Tiny Guy's own names; [options] declares it.
	copy := hostsCopy(t)
	for _, name := range []string{"COMPOSE_PROFILES", "PORT", "COMPOSE_FILE"} {
		if e := detectText(t, copy, "[env]\n"+name+" = \"search\"\n").Error; e !=
			"env: "+name+" isn't allowed (UPPER_CASE, and not one Tiny Guy sets itself)" {
			t.Error(e)
		}
		if e := detectText(t, copy, "[secrets]\n"+name+" = \"x\"\n").Error; e !=
			"secrets: "+name+" isn't allowed (UPPER_CASE, and not one the host sets itself)" {
			t.Error(e)
		}
	}
	write(t, filepath.Join(copy, RecipeFile), "[options.COMPOSE_PROFILES]\nchoices = [\"\", \"search\"]\ndefault = \"\"\n")
	if opts, _ := DeclaredOptions(copy); !reflect.DeepEqual(opts.Names(), []string{"COMPOSE_PROFILES"}) {
		t.Fatal(opts.Names())
	}
	if e := Detect(copy).Error; e != "" {
		t.Fatal(e)
	}
}

func TestOtherHostsARefusedFileRefusesItsOptionsToo(t *testing.T) {
	copy := hostsCopy(t)
	write(t, filepath.Join(copy, RecipeFile), "spec = 2\n[options.A]\ndefault = \"1\"\n")
	opts, err := DeclaredOptions(copy)
	if opts.Len() != 0 || err != ".tinyguy.toml: written for spec 2; this Tiny Guy reads up to spec 1 (upgrade Tiny Guy)" {
		t.Fatal(opts.Names(), err)
	}
}
