package serve

// tests/test_errors.py's TableTests and ReadTests: the [errors] table, and reading a copy's
// sources as the person (since it last started), `dev errors` and the prompt.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var errorsData = filepath.Join("..", "..", "tests", "data", "errors")

func es(kv ...string) []ErrorSource {
	var out []ErrorSource
	for i := 0; i < len(kv); i += 3 {
		if kv[i] == "file" {
			out = append(out, ErrorSource{File: kv[i+1], Format: kv[i+2]})
		} else {
			out = append(out, ErrorSource{Service: kv[i+1], Format: kv[i+2]})
		}
	}
	return out
}

func tableCopy(t *testing.T) string {
	copy := t.TempDir()
	write(t, filepath.Join(copy, "compose.yaml"), "services: {}\n")
	return copy
}

func TestErrorsSources(t *testing.T) {
	copy := tableCopy(t)
	r := detectText(t, copy, `[errors]
files = ["storage/logs/app.log", { path = "w.jsonl", format = "json-lines" }]
services = ["php", { service = "nginx", format = "nginx" }]
format = "php-fpm"
`)
	if r.Error != "" || r.Kind != "compose" { // [errors] alone: the rules decide how it runs
		t.Fatalf("%q %q", r.Error, r.Kind)
	}
	want := es("file", "storage/logs/app.log", "php-fpm", "file", "w.jsonl", "json-lines",
		"service", "php", "php-fpm", "service", "nginx", "nginx")
	if !reflect.DeepEqual(r.Errors, want) {
		t.Fatalf("%+v", r.Errors)
	}
	if got := detectText(t, copy, "[errors]\nservices = [\"web\"]\n").Errors; !reflect.DeepEqual(got, es("service", "web", "plain")) {
		t.Fatalf("%+v", got)
	}
	back := detectText(t, copy, r.ToTOML()) // the gear's file reads back the same
	if !reflect.DeepEqual(back.Errors, r.Errors) {
		t.Fatalf("%+v", back.Errors)
	}
	b, _ := json.Marshal(r.Errors[0])
	if string(b) != `{"file":"storage/logs/app.log","format":"php-fpm"}` {
		t.Fatal(string(b))
	}
}

func TestErrorsMistakesRefuseTheFile(t *testing.T) {
	copy := tableCopy(t)
	for _, x := range [][2]string{
		{"[errors]\nfiles = \"a.log\"\n", "errors: files must be a list"},
		{"[errors]\nfiles = [\"/var/log/a.log\"]\n", "must be a path inside the repository"},
		{"[errors]\nfiles = [\"logs/../../a.log\"]\n", "must be a path inside the repository"},
		{"[errors]\nfiles = [\"a.log\"]\nformat = \"syslog\"\n", "format must be one of php-fpm, nginx, json-lines, plain"},
		{"[errors]\nfiles = [{ path = \"a.log\", format = \"xml\" }]\n", "a.log: format must be one of"},
		{"[errors]\nservices = [\"php; rm -rf ~\"]\n", "isn't a compose service name"},
		{"[errors]\nservices = [{ name = \"php\" }]\n", "unknown key(s) name"},
		{"[errors]\nservices = [3]\n", "each of services is a service name"},
		{"[errors]\nlevel = \"warning\"\nfiles = [\"a.log\"]\n", "errors: unknown key(s): level"},
		{"[errors]\n", "needs files or services"},
		{"errors = [\"a.log\"]\n", "errors must be a table"},
	} {
		r := detectText(t, copy, x[0])
		if r.Kind != "none" || !strings.Contains(r.Error, x[1]) {
			t.Errorf("%q: %q %q", x[0], r.Kind, r.Error)
		}
	}
}

func TestErrorsXNamesInASourcesTable(t *testing.T) {
	r := detectText(t, tableCopy(t), "[errors]\nx-toby-retention = 7\nfiles = [{ path = \"a.log\", x-toby-tag = \"app\" }]\n")
	if r.Error != "" || !reflect.DeepEqual(r.Errors, es("file", "a.log", "plain")) {
		t.Fatalf("%q %+v", r.Error, r.Errors)
	}
	if !reflect.DeepEqual(r.Ignored, []string{"errors.x-toby-retention", "errors.files[0].x-toby-tag"}) {
		t.Fatal(r.Ignored)
	}
}

func TestErrorsReservedNames(t *testing.T) {
	copy := tableCopy(t)
	for _, name := range []string{"ERRORS_URL", "ERRORS_TOKEN"} {
		if OptionNameOK(name) {
			t.Error(name)
		}
		contains(t, detectText(t, copy, "[env]\n"+name+" = \"x\"\n").Error, "isn't allowed")
	}
	if !OptionNameOK("ERRORS_SHOWN") {
		t.Error("ERRORS_SHOWN")
	}
}

// ------------------------------------------------------------------ ReadTests

type readEnv struct {
	home, copy, log, sd string
	docker              [][]string
}

func newReadEnv(t *testing.T) *readEnv {
	e := &readEnv{home: t.TempDir()}
	e.copy = filepath.Join(e.home, "projects", "shop")
	mkdir(t, filepath.Join(e.copy, "storage", "logs"))
	write(t, filepath.Join(e.copy, "compose.yaml"), "services: {}\n")
	write(t, filepath.Join(e.copy, RecipeFile), "[errors]\nfiles = [\"storage/logs/php_errors.log\"]\n"+
		"services = [{ service = \"nginx\", format = \"nginx\" }]\nformat = \"php-fpm\"\n")
	e.log = filepath.Join(e.copy, "storage", "logs", "php_errors.log")
	write(t, e.log, readFile(t, filepath.Join(errorsData, "php_errors.log")))
	e.sd = StateDir(e.home, "shop")
	write(t, filepath.Join(e.sd, "ports.env"), "PORT=20000\n")
	nginx := readFile(t, filepath.Join(errorsData, "nginx.log"))
	fakeRun(t, func(c Cmd) (Result, error) {
		e.docker = append(e.docker, c.Args)
		if len(c.Args) >= 3 && c.Args[0] == "docker" && c.Args[1] == "compose" && c.Args[2] == "logs" {
			var b strings.Builder
			for i, x := range strings.Split(strings.TrimRight(nginx, "\n"), "\n") {
				fmt.Fprintf(&b, "2026-12-08T20:21:%02d.000000000Z %s\n", i, x)
			}
			return Result{Stdout: []byte(b.String())}, nil
		}
		return Result{}, nil
	})
	return e
}

func (e *readEnv) logsCmd(t *testing.T) []string {
	for _, c := range e.docker {
		if len(c) >= 3 && c[0] == "docker" && c[1] == "compose" && c[2] == "logs" {
			return c
		}
	}
	t.Fatal("no docker compose logs")
	return nil
}

func appendTo(t *testing.T, p, text string) {
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(text)
	f.Close()
}

func TestReadFilesAndServices(t *testing.T) {
	e := newReadEnv(t)
	r := ReadErrors(e.home, "shop", false)
	if !r.Declared || !reflect.DeepEqual(r.Sources, []string{"storage/logs/php_errors.log", "service nginx"}) || len(r.Notes) != 0 {
		t.Fatalf("%+v", r)
	}
	if r.Count != 5+5 {
		t.Fatal(r.Count)
	}
	srcs := map[string]bool{}
	for _, g := range r.Groups {
		srcs[g.Source] = true
	}
	if len(srcs) != 2 || !srcs["storage/logs/php_errors.log"] || !srcs["service nginx"] {
		t.Fatal(srcs)
	}
	if r.Groups[0].Source != "service nginx" { // Docker's times: the newest
		t.Fatal(r.Groups[0].Source)
	}
	logs := e.logsCmd(t)
	if logs[len(logs)-1] != "nginx" || !has(logs, "--timestamps") || has(logs, "--since") {
		t.Fatal(logs)
	}
}

func TestReadSinceTheCopyStarted(t *testing.T) {
	e := newReadEnv(t)
	r := Detect(e.copy)
	if n := ReadErrors(e.home, "shop", true).Count; n != 0 { // not started since [errors] was read
		t.Fatal(n)
	}
	if err := MarkErrorsStart(e.copy, r, e.sd); err != nil {
		t.Fatal(err)
	}
	appendTo(t, e.log, "[08-Dec-2026 21:00:00 UTC] PHP Warning:  Undefined variable $later in /var/www/html/a.php on line 9\n")
	got := ReadErrors(e.home, "shop", true)
	var files []string
	for _, g := range got.Groups {
		if g.Source != "service nginx" {
			files = append(files, g.Message[:30])
		}
	}
	if !reflect.DeepEqual(files, []string{"Warning: Undefined variable $l"}) {
		t.Fatal(files)
	}
	if !has(e.logsCmd(t), "--since") { // the services' output since the start too
		t.Fatal(e.logsCmd(t))
	}
	// a log replaced (rotated) since the start: all of it counts
	os.Remove(e.log)
	write(t, e.log, "[08-Dec-2026 21:00:01 UTC] PHP Warning:  x in /a.php on line 1\n")
	n := 0
	for _, g := range ReadErrors(e.home, "shop", true).Groups {
		if g.Source != "service nginx" {
			n++
		}
	}
	if n != 1 {
		t.Fatal(n)
	}
}

func TestReadOnlyTheLastPartOfABigFile(t *testing.T) {
	e := newReadEnv(t)
	old := ErrorsReadBytes
	ErrorsReadBytes = 400
	defer func() { ErrorsReadBytes = old }()
	text := readFile(t, e.log)
	_, want, _ := strings.Cut(text[len(text)-400:], "\n")
	if got, _ := fileTail(e.log, 0); got != want {
		t.Fatalf("%q", got)
	}
	write(t, e.log, strings.Repeat("x", 100)+"\n")
	if got, _ := fileTail(e.log, 0); got != strings.Repeat("x", 100)+"\n" {
		t.Fatalf("%q", got)
	}
}

func TestReadPathsStayInsideTheCopy(t *testing.T) {
	e := newReadEnv(t)
	outside := filepath.Join(e.home, "secret.log")
	write(t, outside, "[08-Dec-2026 21:00:00 UTC] PHP Warning:  secret in /a.php on line 1\n")
	os.Remove(e.log)
	os.Symlink(outside, e.log)
	r := ReadErrors(e.home, "shop", false)
	b, _ := json.Marshal(r.Groups)
	if strings.Contains(string(b), "secret") {
		t.Fatal(string(b))
	}
	if !has(r.Notes, "storage/logs/php_errors.log: no such file in the copy") {
		t.Fatal(r.Notes)
	}
}

func TestReadWhatCantBeReadIsSaid(t *testing.T) {
	e := newReadEnv(t)
	os.Remove(filepath.Join(e.sd, "ports.env"))
	os.Remove(e.log)
	r := ReadErrors(e.home, "shop", false)
	if !reflect.DeepEqual(r.Notes, []string{"storage/logs/php_errors.log: no such file in the copy",
		"service nginx: the site hasn't been started yet"}) {
		t.Fatal(r.Notes)
	}
	write(t, filepath.Join(e.copy, RecipeFile), "[serve]\ncommand = \"x\"\n")
	if ReadErrors(e.home, "shop", false).Declared {
		t.Fatal("declared")
	}
}

func TestReadCountIsKeptForAWhile(t *testing.T) {
	e := newReadEnv(t)
	MarkErrorsStart(e.copy, Detect(e.copy), e.sd)
	appendTo(t, e.log, "[08-Dec-2026 21:00:00 UTC] PHP Warning:  a in /a.php on line 1\n")
	if n := ErrorCount(e.home, "shop"); n != 1+5 {
		t.Fatal(n)
	}
	appendTo(t, e.log, "[08-Dec-2026 21:00:01 UTC] PHP Warning:  b in /a.php on line 1\n")
	if n := ErrorCount(e.home, "shop"); n != 6 { // kept
		t.Fatal(n)
	}
	var kept map[string]any
	json.Unmarshal([]byte(readFile(t, filepath.Join(e.sd, ErrorsCount))), &kept)
	kept["at"] = kept["at"].(float64) - ErrorsCountTTL - 1
	b, _ := json.Marshal(kept)
	write(t, filepath.Join(e.sd, ErrorsCount), string(b))
	if n := ErrorCount(e.home, "shop"); n != 7 {
		t.Fatal(n)
	}
	MarkErrorsStart(e.copy, Detect(e.copy), e.sd) // a restart: from 0 again
	if n := ErrorCount(e.home, "shop"); n != 5 {  // (the fake service's output)
		t.Fatal(n)
	}
}

func TestStartMarksTheStart(t *testing.T) {
	// start keeps the time and each file's size before anything runs.
	e := newReadEnv(t)
	atHome(t, e.home)
	quiet(t)
	oldNeeds, oldCS := CheckTools, ComposeServices
	CheckTools = func(Recipe, map[string]string) error { return nil }
	ComposeServices = func(string, Recipe) ComposeInfo {
		return ComposeInfo{Services: NewOMap[Service](), ExternalNetworks: []string{}}
	}
	defer func() { CheckTools, ComposeServices = oldNeeds, oldCS }()
	var ex *exitError
	if err := Start("shop"); !errors.As(err, &ex) { // stops at "no site service"
		t.Fatal(err)
	}
	var mark struct {
		Started float64          `json:"started"`
		Files   map[string][]any `json:"files"`
	}
	json.Unmarshal([]byte(readFile(t, filepath.Join(e.sd, ErrorsStart))), &mark)
	st, _ := os.Stat(e.log)
	if mark.Files["storage/logs/php_errors.log"][1].(float64) != float64(st.Size()) {
		t.Fatal(mark.Files)
	}
	if float64(time.Now().Unix())-mark.Started >= 60 {
		t.Fatal(mark.Started)
	}
}

func TestErrorsCommandLine(t *testing.T) {
	e := newReadEnv(t)
	atHome(t, e.home)
	_, text, _ := mainOut("errors", "shop")
	if !strings.HasPrefix(text, "shop: 10 errors (8 different), newest first; read from the last 2 MB of "+
		"storage/logs/php_errors.log, service nginx\n") {
		t.Fatal(text)
	}
	contains(t, text, "\n2x fatal, last 2026-12-08 20:19:42 UTC, storage/logs/php_errors.log\n"+
		"  Fatal error: Uncaught RuntimeException: Payment gateway timeout for order 1043 in "+
		"/var/www/html/fatal.php:3\n    Stack trace:\n")
	_, first, _ := mainOut("errors", "shop", "--json")
	_, counts, _ := mainOut("error-counts", "shop", "../x")
	var res map[string]any
	json.Unmarshal([]byte(first), &res)
	if res["count"].(float64) != 10 || strings.Count(first, "\n") != 1 {
		t.Fatal(first)
	}
	if counts != "{\"shop\": 0}\n" { // not started since; bad names left out
		t.Fatal(counts)
	}
	_, out, _ := mainOut("prompt", "shop") // what the copy's Claude is told
	contains(t, out, "this copy's errors are written to storage/logs/php_errors.log (php-fpm), the nginx service's "+
		"output (nginx)")
	contains(t, out, "`dev errors shop` lists them")
	os.Remove(filepath.Join(e.copy, RecipeFile))
	_, out, _ = mainOut("errors", "shop")
	contains(t, out, "has no [errors] table")
}
