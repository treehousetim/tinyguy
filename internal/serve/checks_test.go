package serve

// tests/test_checks.py's ParseTests, RunnerTests and ClaudeTests: the [checks] parser, the
// runner (`tinyguy serve check`), the results the dashboard reads, and what the copy's
// Claude is told. (Its HelperTests are the helper-sites unit's.)

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const junit = `<testsuites><testsuite name="s"><testcase name="adds" classname="Math"/>` +
	`<testcase name="divides" classname="Math"><failure message="expected 2, got 3">at line 4</failure></testcase>` +
	`<testcase name="boots" classname="App"><error message="no db"/></testcase></testsuite></testsuites>`

func TestChecksKeysAndDefaults(t *testing.T) {
	r := detectText(t, t.TempDir(), "[checks.test]\nrun = \"./test\"\nneeds = \"site\"\nreport = \"build/j.xml\"\nrequired = true\n"+
		"timeout = 900\n\n[checks.lint]\nrun = \"npm run lint\"\n")
	if r.Error != "" || r.Kind != "none" { // checks alone: code only, and checked
		t.Fatalf("%q %q", r.Error, r.Kind)
	}
	want := []Check{{"test", "./test", "site", "build/j.xml", true, 900}, {"lint", "npm run lint", "none", "", false, 0}}
	if !reflect.DeepEqual(r.Checks, want) {
		t.Fatalf("%+v", r.Checks)
	}
	if s := ChecksSummary(r.Checks); s != "test (required, needs the site): ./test; lint: npm run lint" {
		t.Fatal(s)
	}
}

func TestChecksABadCheckRefusesTheFile(t *testing.T) {
	r := detectText(t, t.TempDir(), "[serve]\ncommand = \"x\"\n[checks.test]\nrun = \"x\"\ntimeout = true\n")
	if r.Kind != "none" || r.Error != "checks.test: timeout must be a whole number of seconds, 1 or higher" {
		t.Fatalf("%q %q", r.Kind, r.Error)
	}
}

func TestChecksTOMLShowsTheChecks(t *testing.T) {
	r := detectText(t, t.TempDir(), "[serve]\ncommand = \"x\"\n[checks.test]\nrun = \"./t\"\nrequired = true\n[checks.lint]\nrun = \"l\"\n")
	contains(t, r.ToTOML(), "[checks.test]\nrun = \"./t\"\nrequired = true\n\n[checks.lint]\nrun = \"l\"\n")
}

func TestChecksTimeoutDefaultAndCeiling(t *testing.T) {
	if CheckTimeoutOf(Check{}) != CheckTimeout || CheckTimeoutOf(Check{Timeout: 60}) != 60 ||
		CheckTimeoutOf(Check{Timeout: 99999}) != CheckTimeoutMax {
		t.Fatal("timeouts")
	}
}

// ------------------------------------------------------------------ the runner

type runner struct {
	home, copy, sd string
}

func newRunner(t *testing.T) *runner {
	home := t.TempDir()
	r := &runner{home: home, copy: filepath.Join(home, "projects", "web"), sd: StateDir(home, "web")}
	mkdir(t, filepath.Join(r.copy, ".git"))
	t.Setenv("HOME", home)
	quiet(t)
	return r
}

func (r *runner) write(t *testing.T, text string) { write(t, filepath.Join(r.copy, RecipeFile), text) }

func (r *runner) run(t *testing.T, names ...string) (int, error) {
	return RunChecks("web", names, false)
}

func (r *runner) mustRun(t *testing.T, names ...string) int {
	t.Helper()
	rc, err := r.run(t, names...)
	if err != nil {
		t.Fatal(err)
	}
	return rc
}

// state is checks_state as the dashboard reads it (through JSON).
func (r *runner) state(t *testing.T) map[string]any {
	var out map[string]any
	if err := json.Unmarshal([]byte(dumps(ChecksState(r.home, "web", nil, false))), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (r *runner) result(t *testing.T, name string) map[string]any {
	for _, c := range r.state(t)["checks"].([]any) {
		c := c.(map[string]any)
		if c["name"] == name {
			res, _ := c["result"].(map[string]any)
			return res
		}
	}
	t.Fatalf("no check %s", name)
	return nil
}

func TestRunnerResultsInOrderAndTheFailedRequiredOne(t *testing.T) {
	r := newRunner(t)
	write(t, filepath.Join(r.copy, "build", "junit.xml"), "<old/>")
	r.write(t, "[checks.test]\nrun = \"echo $PROBE > out.txt; cp j.xml build/junit.xml; echo ran; exit 3\"\n"+
		"report = \"build/junit.xml\"\nrequired = true\n\n[checks.lint]\nrun = \"echo ok\"\n\n"+
		"[env]\nPROBE = \"from-env\"\n")
	write(t, filepath.Join(r.copy, "j.xml"), junit)
	if rc := r.mustRun(t); rc != 1 {
		t.Fatal(rc)
	}
	if s := strings.TrimSpace(readFile(t, filepath.Join(r.copy, "out.txt"))); s != "from-env" { // the copy's environment
		t.Fatal(s)
	}
	test, lint := r.result(t, "test"), r.result(t, "lint")
	if test["status"] != "failed" || test["exit"] != 3.0 {
		t.Fatal(test)
	}
	contains(t, test["tail"].(string), "ran")
	rep := test["report"].(map[string]any)
	if rep["total"] != 3.0 || rep["failed"] != 2.0 {
		t.Fatal(rep)
	}
	var cases [][4]any
	for _, c := range rep["cases"].([]any) {
		c := c.(map[string]any)
		cases = append(cases, [4]any{c["classname"], c["name"], c["kind"], c["message"]})
	}
	if !reflect.DeepEqual(cases, [][4]any{{"Math", "divides", "failure", "expected 2, got 3"}, {"App", "boots", "error", "no db"}}) {
		t.Fatal(cases)
	}
	if lint["status"] != "passed" || !(test["finished"].(float64) < lint["started"].(float64)+1) {
		t.Fatal(lint)
	}
	st := r.state(t)
	if !reflect.DeepEqual(st["failed_required"], []any{"test"}) || st["running"] != false {
		t.Fatal(st)
	}
	if !isFile(filepath.Join(r.sd, "checks", "test.log")) {
		t.Fatal("no log")
	}
	var brief map[string]any
	json.Unmarshal([]byte(dumps(ChecksState(r.home, "web", nil, true))), &brief)
	want := map[string]any{"name": "test", "required": true, "needs": "none",
		"result": map[string]any{"status": "failed", "finished": test["finished"]}}
	if got := brief["checks"].([]any)[0]; !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	// the brief form's keys in the Python's order
	if s := dumps(ChecksState(r.home, "web", nil, true)); !strings.HasPrefix(s, `{"checks": [{"name": "test", "required": true, "needs": "none", "result": {"status": "failed", "finished": `) {
		t.Fatal(s)
	}
}

func TestRunnerOneCheckKeepsTheOthersResults(t *testing.T) {
	r := newRunner(t)
	r.write(t, "[checks.test]\nrun = \"exit 1\"\nrequired = true\n[checks.lint]\nrun = \"true\"\n")
	r.mustRun(t)
	r.write(t, "[checks.test]\nrun = \"true\"\nrequired = true\n[checks.lint]\nrun = \"exit 1\"\n")
	if rc := r.mustRun(t, "test"); rc != 0 {
		t.Fatal(rc)
	}
	if r.result(t, "test")["status"] != "passed" || r.result(t, "lint")["status"] != "passed" {
		t.Fatal(r.state(t))
	}
	if fr := r.state(t)["failed_required"]; !reflect.DeepEqual(fr, []any{}) {
		t.Fatal(fr)
	}
	_, err := r.run(t, "nope")
	var ex *exitError
	if !errors.As(err, &ex) || !strings.Contains(ex.msg, "No check called nope") {
		t.Fatal(err)
	}
}

func TestRunnerAnOldReportIsRemovedAndAMissingOneNoted(t *testing.T) {
	r := newRunner(t)
	write(t, filepath.Join(r.copy, "junit.xml"), junit)
	r.write(t, "[checks.test]\nrun = \"true\"\nreport = \"junit.xml\"\n")
	r.mustRun(t)
	if exists(filepath.Join(r.copy, "junit.xml")) {
		t.Fatal("old report kept")
	}
	res := r.result(t, "test")
	if res["status"] != "passed" || res["report"].(map[string]any)["note"] != "the check didn't write its report" {
		t.Fatal(res)
	}
	r.write(t, "[checks.test]\nrun = \"echo not xml > junit.xml; false\"\nreport = \"junit.xml\"\n")
	r.mustRun(t)
	res = r.result(t, "test")
	if res["status"] != "failed" { // the exit code decides
		t.Fatal(res)
	}
	contains(t, res["report"].(map[string]any)["note"].(string), "isn't JUnit XML")
}

func TestRunnerReportIsRelativeToDir(t *testing.T) {
	r := newRunner(t)
	write(t, filepath.Join(r.copy, "app", "compose.yaml"), "services: {}\n")
	r.write(t, "[serve]\ndir = \"app\"\nup = \"./up\"\n[checks.test]\nrun = \"pwd > where; cp ../j.xml out.xml\"\nreport = \"out.xml\"\n")
	write(t, filepath.Join(r.copy, "j.xml"), junit)
	old := ProjectName
	ProjectName = func(string, string, string, Recipe, map[string]string) (string, string) { return "web", "" }
	defer func() { ProjectName = old }()
	r.mustRun(t)
	if got := resolve(strings.TrimSpace(readFile(t, filepath.Join(r.copy, "app", "where")))); got != resolve(filepath.Join(r.copy, "app")) {
		t.Fatal(got)
	}
	if n := r.result(t, "test")["report"].(map[string]any)["total"]; n != 3.0 {
		t.Fatal(n)
	}
}

func TestRunnerTimeoutStopsTheWholeGroup(t *testing.T) {
	r := newRunner(t)
	r.write(t, "[checks.slow]\nrun = \"sleep 60 & echo $! > child; sleep 60\"\ntimeout = 1\n")
	start := time.Now()
	if rc := r.mustRun(t); rc != 1 {
		t.Fatal(rc)
	}
	if time.Since(start) >= 30*time.Second {
		t.Fatal(time.Since(start))
	}
	res := r.result(t, "slow")
	if res["status"] != "timed out" || res["exit"] != nil {
		t.Fatal(res)
	}
	contains(t, res["note"].(string), "timed out after 1 s")
	child, _ := strconv.Atoi(strings.TrimSpace(readFile(t, filepath.Join(r.copy, "child"))))
	time.Sleep(200 * time.Millisecond)
	if err := syscall.Kill(child, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("the check's child is still there: %v", err)
	}
}

func TestRunnerASecondRunIsRefusedWhileOneRuns(t *testing.T) {
	r := newRunner(t)
	r.write(t, "[checks.test]\nrun = \"true\"\n")
	mkdir(t, r.sd)
	fd, err := syscall.Open(filepath.Join(r.sd, ChecksLock), syscall.O_RDWR|syscall.O_CREAT, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	syscall.Flock(fd, syscall.LOCK_EX)
	if !ChecksRunning(r.sd) {
		t.Fatal("not running")
	}
	_, err = r.run(t)
	var ex *exitError
	if !errors.As(err, &ex) || !strings.Contains(ex.msg, "already running") {
		t.Fatal(err)
	}
	syscall.Close(fd)
	if ChecksRunning(r.sd) {
		t.Fatal("still running")
	}
}

func TestRunnerAStoppedRunKeepsTheEarlierResults(t *testing.T) {
	r := newRunner(t)
	r.write(t, "[checks.test]\nrun = \"true\"\n[checks.slow]\nrun = \"exit 1\"\n")
	r.mustRun(t)
	r.write(t, "[checks.test]\nrun = \"true\"\n[checks.slow]\nrun = \"sleep 30\"\n")
	timer := time.AfterFunc(time.Second, func() { syscall.Kill(os.Getpid(), syscall.SIGTERM) })
	defer timer.Stop()
	if rc := r.mustRun(t); rc != 130 {
		t.Fatal(rc)
	}
	st := r.state(t)
	if r.result(t, "test")["status"] != "passed" || r.result(t, "slow")["status"] != "failed" { // its result from before
		t.Fatal(st)
	}
	run := st["run"].(map[string]any)
	if run["stopped"] != true || run["stopped_at"] != "slow" {
		t.Fatal(run)
	}
}

func TestRunnerAResultLeftRunningShowsAsStopped(t *testing.T) {
	r := newRunner(t)
	r.write(t, "[checks.test]\nrun = \"true\"\n")
	write(t, filepath.Join(r.sd, ChecksFile), `{"results": {"test": {"status": "running"}}}`)
	if s := r.result(t, "test")["status"]; s != "stopped" {
		t.Fatal(s)
	}
}

func TestRunnerSiteCheckNotRun(t *testing.T) {
	r := newRunner(t)
	r.write(t, "[checks.e2e]\nrun = \"true\"\nneeds = \"site\"\nrequired = true\n")
	r.mustRun(t)
	res := r.result(t, "e2e")
	if res["status"] != "not run" {
		t.Fatal(res)
	}
	contains(t, res["note"].(string), "isn't served")
	if fr := r.state(t)["failed_required"]; !reflect.DeepEqual(fr, []any{"e2e"}) { // not run counts as failed
		t.Fatal(fr)
	}
}

func TestRunnerSiteCheckWaitsForHealth(t *testing.T) {
	r := newRunner(t)
	write(t, filepath.Join(r.copy, "compose.yaml"), "services: {}\n")
	r.write(t, "[serve]\nhealth = \"/up\"\n[checks.e2e]\nrun = \"echo $PORT > port\"\nneeds = \"site\"\n")
	write(t, filepath.Join(r.sd, "ports.env"), "PORT=20000\n")
	answers := []bool{false, true}
	var asked [2]any
	oldAns, oldUnit, oldPN, oldSleep := SiteAnswers, UnitState, ProjectName, sleep
	SiteAnswers = func(p int, h string) bool { asked = [2]any{p, h}; a := answers[0]; answers = answers[1:]; return a }
	UnitState = func(string, map[string]string) string { return "active" }
	ProjectName = func(string, string, string, Recipe, map[string]string) (string, string) { return "web", "" }
	sleep = func(time.Duration) {}
	defer func() { SiteAnswers, UnitState, ProjectName, sleep = oldAns, oldUnit, oldPN, oldSleep }()
	r.mustRun(t)
	if asked != [2]any{20000, "/up"} {
		t.Fatal(asked)
	}
	if s := r.result(t, "e2e")["status"]; s != "passed" {
		t.Fatal(s)
	}
	if p := strings.TrimSpace(readFile(t, filepath.Join(r.copy, "port"))); p != "20000" {
		t.Fatal(p)
	}
}

func TestClaudePromptAndEnv(t *testing.T) {
	home := t.TempDir()
	copy := filepath.Join(home, "projects", "web")
	write(t, filepath.Join(copy, RecipeFile), "[checks.test]\nrun = \"./test\"\nrequired = true\n[checks.lint]\nrun = \"./lint\"\n")
	text := ChecksPrompt("web", Detect(copy))
	for _, s := range []string{"- test (required): ./test", "- lint: ./lint", "`dev check web`", "every required check passes (test)"} {
		contains(t, text, s)
	}
	t.Setenv("HOME", home)
	_, out, _ := mainOut("env", "web")
	contains(t, out, "TINYGUY_CHECKS=test (required): ./test; lint: ./lint\n")
	write(t, filepath.Join(copy, RecipeFile), "[serve]\ncommand = \"x\"\n")
	if s := ChecksPrompt("web", Detect(copy)); s != "" {
		t.Fatal(s)
	}
}

// site_answers sends the health path as written (http.client does no URL parsing), with
// Host: 127.0.0.1:<port>, and doesn't follow redirects.
func TestSiteAnswersSendsThePathAsWritten(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	got := make(chan string, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(c).ReadString('\n')
			got <- strings.TrimSpace(line)
			c.Write([]byte("HTTP/1.1 302 Found\r\nLocation: /elsewhere\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"))
			c.Close()
		}
	}()
	for _, tc := range []struct {
		path, line string
		ok         bool
	}{
		{"/x%zz?a=1", "GET /x%zz?a=1 HTTP/1.1", true},
		{"//double", "GET //double HTTP/1.1", true},
		{"", "GET / HTTP/1.1", true},
	} {
		if ok := siteAnswers(port, tc.path); ok != tc.ok {
			t.Errorf("%q: %v", tc.path, ok)
		}
		if l := <-got; l != tc.line {
			t.Errorf("%q: sent %q", tc.path, l)
		}
	}
}
