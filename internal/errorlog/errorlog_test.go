package errorlog

// tests/test_errors.py's FormatTests: each format on lines from the real programs
// (php-fpm 8.3 and nginx 1.29 in Docker, PHP's error_log, pino, Go's log/slog, Monolog,
// Python's logging), the levels table in docs/REPO-CONFIG.md, normalizing and times.

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/pystr"
)

var data = filepath.Join("..", "..", "tests", "data", "errors")

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(data, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func groups(t *testing.T, name, format string, stamped bool) []*Group {
	return GroupAll([]Source{{name, format, Parse(read(t, name), format, stamped)}})
}

type row struct {
	count   int
	level   string
	message string
}

func rows(g []*Group, n int) []row {
	out := make([]row, len(g))
	for i, x := range g {
		out[i] = row{x.Count, x.Level, pystr.Head(x.Message, n)}
	}
	return out
}

func near(a *float64, b float64, places int) bool {
	return a != nil && math.Abs(*a-b) < 0.5*math.Pow(10, -float64(places))
}

func TestPHPFPMInDocker(t *testing.T) {
	g := groups(t, "php-fpm-docker.log", "php-fpm", true)
	want := []row{
		{2, "fatal", "[pool www] child 8 exited on signal 15 (SIGTERM) after 1.010"}, // a child killed
		{2, "fatal", "[pool www] child 8, script '/var/www/html/slow.php' (request"}, // ... terminating
		{2, "fatal", "Fatal error: Uncaught RuntimeException: Payment gateway time"},
		{1, "fatal", "Fatal error: Uncaught Error: Call to undefined function unde"},
		{1, "warning", "Warning: Undefined array key \"missing\" in /var/www/html/warn"},
		{1, "warning", "Warning: Undefined variable $undefinedTotal in /var/www/html"},
	}
	if got := rows(g, 60); !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	fatal := g[2]
	// the stack trace, also when php-fpm's access line comes between it and the error
	if !reflect.DeepEqual(fatal.Detail, []string{"Stack trace:", "#0 /var/www/html/fatal.php(5): charge(1043)", "#1 {main}",
		"  thrown in /var/www/html/fatal.php on line 3"}) {
		t.Fatal(fatal.Detail)
	}
	if d := g[3].Detail; d[len(d)-1] != "  thrown in /var/www/html/warn.php on line 7" {
		t.Fatal(d)
	}
	if !strings.Contains(fatal.Message, "order 1043") { // the latest of the two
		t.Fatal(fatal.Message)
	}
	if !near(fatal.LastSeen, 1796761176.996, 2) { // Docker's time, UTC
		t.Fatal(*fatal.LastSeen)
	}
	b, _ := json.Marshal(g)
	if strings.Contains(string(b), "Deprecated") { // not an error
		t.Fatal("Deprecated")
	}
	if !strings.Contains(read(t, "php-fpm-docker.log"), "NOTICE: fpm is running") { // and NOTICE lines aren't either
		t.Fatal("data")
	}
}

func TestPHPErrorLog(t *testing.T) {
	g := groups(t, "php_errors.log", "php-fpm", false)
	var got [][2]any
	for _, x := range g {
		got = append(got, [2]any{x.Count, x.Level})
	}
	if !reflect.DeepEqual(got, [][2]any{{2, "fatal"}, {1, "fatal"}, {1, "warning"}, {1, "warning"}}) {
		t.Fatal(got)
	}
	if *g[0].LastSeen != 1796761182.0 { // [08-Dec-2026 20:19:42 UTC]
		t.Fatal(*g[0].LastSeen)
	}
	if len(g[0].Detail) != 4 {
		t.Fatal(g[0].Detail)
	}
}

func TestPHPFPMDecoratedWorkerOutput(t *testing.T) {
	// php-fpm with decorate_workers_output on: a worker's lines are wrapped.
	text := "[08-Dec-2026 20:19:36] WARNING: [pool www] child 7 said into stderr: \"NOTICE: PHP message: PHP Fatal error:  " +
		"Uncaught Error: Call to undefined function foo() in /var/www/html/index.php:2\"\n" +
		"[08-Dec-2026 20:19:36] WARNING: [pool www] child 7 said into stderr: \"Stack trace:\"\n" +
		"[08-Dec-2026 20:19:36] WARNING: [pool www] child 7 said into stderr: \"#0 {main}\"\n" +
		"[08-Dec-2026 20:19:36] WARNING: [pool www] child 7 said into stderr: \"NOTICE: PHP message: PHP Deprecated:  x\"\n" +
		"[08-Dec-2026 20:19:37] ERROR: unable to bind listening socket for address '9000': Address in use (98)\n"
	e := Parse(text, "php-fpm", false)
	var got [][2]string
	for _, x := range e {
		got = append(got, [2]string{x.Level, pystr.Head(x.Message, 40)})
	}
	if !reflect.DeepEqual(got, [][2]string{{"fatal", "Fatal error: Uncaught Error: Call to und"},
		{"error", "unable to bind listening socket for addr"}}) {
		t.Fatal(got)
	}
	if !reflect.DeepEqual(e[0].Detail, []string{"Stack trace:", "#0 {main}"}) {
		t.Fatal(e[0].Detail)
	}
}

func TestNginx(t *testing.T) {
	g := groups(t, "nginx.log", "nginx", false)
	want := []row{
		{1, "fatal", `open() "/var/cache/nginx/cli`}, // [crit]
		{2, "error", "recv() failed (104: Connecti"},
		{1, "error", "connect() failed (111: Conne"},
		{1, "error", `open() "/var/www/html/missin`},
	}
	if got := rows(g, 28); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	if *g[1].LastSeen != 1796761206.0 { // 2026/12/08 20:20:06, UTC
		t.Fatal(*g[1].LastSeen)
	}
}

func TestJSONLines(t *testing.T) {
	g := groups(t, "app.jsonl", "json-lines", false)
	got := map[string]string{}
	for _, x := range g {
		got[x.Message] = x.Level
	}
	want := map[string]string{
		"database unavailable: connect ECONNREFUSED 127.0.0.1:5432": "error", // pino 50, err.message
		"out of memory":                             "fatal", // pino 60
		"charge failed: gateway timeout":            "error", // slog "ERROR"
		"SQLSTATE[HY000] [2002] Connection refused": "error", // Monolog 400
		"Queue worker stopped":                      "fatal", // Monolog 500 (CRITICAL)
		"job 17 failed":                             "error", // levelname
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	var pino, slog *Group
	for _, x := range g {
		if strings.HasPrefix(x.Message, "database") {
			pino = x
		}
		if strings.HasPrefix(x.Message, "charge") {
			slog = x
		}
	}
	if pino.Detail[0] != "Error: connect ECONNREFUSED 127.0.0.1:5432" {
		t.Fatal(pino.Detail)
	}
	if !near(pino.LastSeen, 1796761237.363, 7) { // milliseconds
		t.Fatal(*pino.LastSeen)
	}
	if !near(slog.LastSeen, 1796761239.164838, 3) { // -06:00 taken into account
		t.Fatal(*slog.LastSeen)
	}
	if g[0].Message != "Queue worker stopped" { // newest first
		t.Fatal(g[0].Message)
	}
}

func TestJSONLevels(t *testing.T) {
	for _, v := range []any{"error", "ERROR", "Err", "critical", "fatal", "emergency", "panic", json.Number("50"),
		json.Number("60"), "50", json.Number("400"), json.Number("500"), json.Number("600")} {
		if JSONLevel(v) == "" {
			t.Error(v)
		}
	}
	for _, v := range []any{"warning", "info", "debug", json.Number("30"), json.Number("40"), json.Number("200"),
		json.Number("300"), json.Number("3"), true, nil, "", "erroneous"} {
		if JSONLevel(v) != "" {
			t.Error(v)
		}
	}
}

func TestPlain(t *testing.T) {
	g := groups(t, "plain.log", "plain", false)
	want := []row{
		{1, "fatal", "local.CRITICAL: Queue worker stopped"}, // Laravel / Monolog's line format
		{1, "error", "local.ERROR: SQLSTATE[HY000] [2002] "},
		{2, "error", "ERROR worker: job 18 failed"},          // Python logging.exception, twice
		{1, "fatal", "FATAL: password authentication faile"}, // no time: after those with one
		{1, "error", "ValueError: invalid literal for int("}, // a traceback on its own
	}
	if got := rows(g, 36); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	if !reflect.DeepEqual(g[1].Detail, []string{"[stacktrace]", "#0 {main}", `"}`}) {
		t.Fatal(g[1].Detail)
	}
	if !reflect.DeepEqual(g[2].Detail, []string{"Traceback (most recent call last):", `  File "/srv/worker.py", line 7, in <module>`,
		"KeyError: 'user_id'"}) {
		t.Fatal(g[2].Detail)
	}
	if g[4].Detail[0] != "Traceback (most recent call last):" {
		t.Fatal(g[4].Detail)
	}
	b, _ := json.Marshal(g)
	if strings.Contains(string(b), "WARNING") { // plain: ERROR, FATAL, CRITICAL or Exception only
		t.Fatal("WARNING")
	}
}

func TestPlainCritical(t *testing.T) {
	// Monolog's CRITICAL (Laravel's log file), with its stack trace, and Python logging's.
	line := `production.CRITICAL: Payment provider unreachable {"exception":"[object] ` +
		`(GuzzleHttp\\\\Exception\\\\ConnectException(code: 0): cURL error 7 at /var/www/html/vendor/guzzlehttp/` +
		`guzzle/src/Handler/CurlFactory.php:275)`
	text := "[2026-12-08 20:21:07] " + line + "\n" +
		"[stacktrace]\n" +
		`#0 /var/www/html/app/Payments.php(41): GuzzleHttp\\\\Client->post()` + "\n" +
		"#1 {main}\n" +
		"\"} \n" +
		"[2026-12-08 20:21:08] " + line + "\n" +
		"2026-12-08 20:21:09,001 CRITICAL app: disk full\n" +
		"[2026-12-08 20:21:10] production.INFO: CRITICALITY is a word, not a level\n"
	g := GroupAll([]Source{{"laravel.log", "plain", Parse(text, "plain", false)}})
	want := []row{{1, "fatal", "CRITICAL app: disk full"}, {2, "fatal", "production.CRITICAL: Payment provider unreachable "}}
	if got := rows(g, 50); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	if len(g[1].Detail) != 0 { // the latest one's
		t.Fatal(g[1].Detail)
	}
	first := Parse(text, "plain", false)[0]
	if !reflect.DeepEqual(first.Detail[:2], []string{"[stacktrace]", `#0 /var/www/html/app/Payments.php(41): GuzzleHttp\\\\Client->post()`}) {
		t.Fatal(first.Detail)
	}
	if *first.Time != 1796761267.0 {
		t.Fatal(*first.Time)
	}
}

func TestPHPFPMSlowlog(t *testing.T) {
	// A slowlog entry, from php-fpm 8.3 in Docker (request_slowlog_timeout = 1s, slowlog =
	// /proc/self/fd/2, a script that sleeps 1.6 s), requested twice.
	g := groups(t, "php-fpm-slowlog.log", "php-fpm", true)
	want := []row{
		{2, "warning", "still running after request_slowlog_timeout: /var/www/html/slow.php"},
		{2, "warning", "[pool www] child 8, script '/var/www/html/slow.php' (request: \"GET /sl"}, // executing too slow
	}
	if got := rows(g, 70); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	if !reflect.DeepEqual(g[0].Detail, []string{"[0x0000ffff8fc15150] usleep() /var/www/html/slow.php:3",
		"[0x0000ffff8fc150f0] wait_for_gateway() /var/www/html/slow.php:8",
		"[0x0000ffff8fc15080] charge() /var/www/html/slow.php:11"}) {
		t.Fatal(g[0].Detail)
	}
	if !near(g[0].LastSeen, 1796763136.403, 2) { // Docker's time
		t.Fatal(*g[0].LastSeen)
	}
	// a slowlog file: the same entries, with the header's time
	var lines []string
	for _, line := range pystr.SplitLines(read(t, "php-fpm-slowlog.log"), false) {
		if strings.HasPrefix(line, "20") {
			line = strings.SplitN(line, " ", 2)[1]
		}
		lines = append(lines, line)
	}
	var got [][2]any
	for _, x := range Parse(strings.Join(lines, "\n"), "php-fpm", false) {
		if strings.HasPrefix(x.Message, "still") {
			got = append(got, [2]any{*x.Time, len(x.Detail)})
		}
	}
	if !reflect.DeepEqual(got, [][2]any{{1796763134.0, 3}, {1796763136.0, 3}}) {
		t.Fatal(got)
	}
	// a header without script_filename is no entry; the lines after it are read as usual
	e := Parse("[08-Dec-2026 20:52:14]  [pool www] pid 7\n[08-Dec-2026 20:52:15] ERROR: x\n", "php-fpm", false)
	if len(e) != 1 || e[0].Level != "error" || e[0].Message != "x" {
		t.Fatal(e)
	}
}

// levelSamples: a line for each name in the levels table of docs/REPO-CONFIG.md, by format.
func levelSamples() map[string]map[string]string {
	js := map[string]string{}
	for _, name := range []string{"fatal", "panic", "emergency", "emerg", "alert", "critical", "crit", "error", "err", "severe"} {
		js[name] = `{"level": "` + name + `", "msg": "x"}`
	}
	for _, n := range []string{"60", "99", "500", "50", "59", "400", "499"} {
		js[n] = `{"level": ` + n + `, "msg": "x"}`
	}
	return map[string]map[string]string{
		"php-fpm": {
			"PHP Fatal error":  "[08-Dec-2026 20:19:42 UTC] PHP Fatal error:  Uncaught Error: x in /a.php:2",
			"PHP Parse error":  "[08-Dec-2026 20:19:42 UTC] PHP Parse error:  syntax error in /a.php on line 2",
			"ALERT":            "[08-Dec-2026 20:19:42] ALERT: [pool www] unable to allocate memory",
			"EMERG":            "[08-Dec-2026 20:19:42] EMERG: unable to read the configuration",
			"exited on signal": "[08-Dec-2026 20:19:42] WARNING: [pool www] child 9 exited on signal 11 (SIGSEGV - core dumped) after 2.1 seconds from start",
			"terminating": "[08-Dec-2026 20:19:42] WARNING: [pool www] child 7, script '/a.php' (request: \"GET /a.php\") " +
				"execution timed out (1.25 sec), terminating",
			"PHP Recoverable fatal error": "[08-Dec-2026 20:19:42 UTC] PHP Recoverable fatal error:  Object of class X " +
				"could not be converted to string in /a.php on line 3",
			"ERROR":       "[08-Dec-2026 20:19:42] ERROR: unable to bind listening socket for address '9000'",
			"PHP Warning": "NOTICE: PHP message: PHP Warning:  Undefined variable $x in /a.php on line 2",
			"WARNING": "[08-Dec-2026 20:19:42] WARNING: [pool www] server reached pm.max_children setting (5), " +
				"consider raising it",
			"script_filename = …": "[08-Dec-2026 20:19:42]  [pool www] pid 7\nscript_filename = /a.php\n" +
				"[0x00007f0a1c615150] sleep() /a.php:3",
		},
		"nginx": {
			"[emerg]": "2026/12/08 20:19:42 [emerg] 1#1: bind() to 0.0.0.0:80 failed (98: Address in use)",
			"[alert]": "2026/12/08 20:19:42 [alert] 1#1: worker process 22 exited on signal 9",
			"[crit]":  "2026/12/08 20:19:42 [crit] 21#21: *9 open() \"/x\" failed (13: Permission denied)",
			"[error]": "2026/12/08 20:19:42 [error] 26#26: *5 open() \"/x\" failed (2: No such file or directory)",
		},
		"json-lines": js,
		"plain": {
			"FATAL":     "FATAL: password authentication failed",
			"CRITICAL":  "[2026-12-08 20:21:07] production.CRITICAL: Queue worker stopped",
			"ERROR":     "[2026-12-08 20:21:07] production.ERROR: job failed",
			"Exception": "java.lang.IllegalStateException: closed",
			"Traceback (most recent call last):": "Traceback (most recent call last):\n  File \"/a.py\", line 1\n" +
				"KeyError: 'x'",
		},
	}
}

func TestLevelsTable(t *testing.T) {
	// docs/REPO-CONFIG.md's levels table and the parser agree: every name in a cell has a
	// line here, and that line is an entry of the cell's level.
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "REPO-CONFIG.md"))
	if err != nil {
		t.Fatal(err)
	}
	section := strings.SplitN(strings.SplitN(string(b), "### Levels\n", 2)[1], "\n#", 2)[0]
	tick := regexp.MustCompile("`([^`]+)`")
	names := func(s string) []string {
		var out []string
		for _, m := range tick.FindAllStringSubmatch(s, -1) {
			out = append(out, m[1])
		}
		return out
	}
	var rows [][]string
	var header string
	for _, r := range strings.Split(section, "\n") {
		if strings.HasPrefix(r, "| `") {
			rows = append(rows, strings.Split(strings.Trim(strings.TrimSpace(r), "|"), " | "))
		}
		if header == "" && strings.HasPrefix(r, "| Format") {
			header = r
		}
	}
	if !reflect.DeepEqual(names(header), Levels) {
		t.Fatal(names(header))
	}
	var formats []string
	for _, r := range rows {
		formats = append(formats, names(r[0])[0])
	}
	if !reflect.DeepEqual(formats, Formats) {
		t.Fatal(formats)
	}
	samples := levelSamples()
	for _, r := range rows {
		format := names(r[0])[0]
		s := samples[format]
		var seen []string
		for i, level := range Levels {
			cell := r[1+i]
			for _, name := range names(cell) {
				seen = append(seen, name)
				var got []string
				for _, e := range Parse(s[name], format, false) {
					got = append(got, e.Level)
				}
				if !reflect.DeepEqual(got, []string{level}) {
					t.Errorf("%s %s: %v, want %s", format, name, got, level)
				}
			}
			if strings.Contains(cell, "none") && strings.TrimSpace(cell) != "none" {
				t.Errorf("%s: %q", format, cell)
			}
		}
		var want []string
		for k := range s {
			want = append(want, k)
		}
		sort.Strings(seen)
		sort.Strings(want)
		if !reflect.DeepEqual(seen, want) {
			t.Errorf("%s: %v, want %v", format, seen, want)
		}
	}
}

func TestNormalize(t *testing.T) {
	n := Normalize
	if n("Payment timeout for order 1042 in /var/www/html/fatal.php:3") != n("Payment timeout for order 1043 in /var/www/html/fatal.php:3") {
		t.Error(1)
	}
	if n("Undefined variable $x in /a.php on line 2") == n("Undefined variable $x in /a.php on line 9") {
		t.Error(2)
	}
	if n("boom in /a.php:3") == n("boom in /a.php:4") {
		t.Error(3)
	}
	if n("job 3f2c9a1e-0b7d-4c55-9a1e-2b3c4d5e6f70 failed") != n("job 0b7d4c55-9a1e-2b3c-3f2c-9a1e4d5e6f71 failed") {
		t.Error(4)
	}
	if n("object 0x7f3a2c at  deadbeef42") != n("object 0x11 at deadbeef43") {
		t.Error(5, n("object 0x7f3a2c at  deadbeef42"))
	}
	if got := n("took 1.25 seconds"); got != "took # seconds" {
		t.Error(got)
	}
}

func TestTimes(t *testing.T) {
	for text, want := range map[string]float64{
		"2026/12/08 20:19:16 [error]":    1796761156.0,
		"[08-Dec-2026 20:19:16 UTC] PHP": 1796761156.0,
		"2026-12-08T14:19:16-06:00":      1796761156.0,
		"2026-12-08 20:19:16,500 ERROR":  1796761156.5,
	} {
		if got := When(text); got == nil || *got != want {
			t.Error(text, got)
		}
	}
	if When("no time here") != nil {
		t.Error("no time")
	}
	if got := WithoutTime("[08-Dec-2026 20:19:33] NOTICE: x"); got != "NOTICE: x" {
		t.Error(got)
	}
	if got := WithoutTime("08-Dec-2026 20:19:33 WARNING: x"); got != "WARNING: x" {
		t.Error(got)
	}
}
