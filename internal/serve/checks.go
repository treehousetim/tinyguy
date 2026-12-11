package serve

// Checks (as the person). `tinyguy serve check <copy> [name ...]`: the dashboard's Run
// checks (a background job the account helper starts as the person: the checks_run op),
// and `dev check` in a terminal or from the copy's Claude. Each check runs in the copy's
// `dir` with the environment migrate gets, as `bash -lc <run>`, in a process group of its
// own; at its timeout the whole group is stopped. The last result of each check is kept in
// the copy's state folder (ChecksFile), its whole output beside it (checks/<name>.log).

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

const (
	CheckTimeout    = 1800 // seconds, when the file gives none
	CheckTimeoutMax = 3600 // Tiny Guy's ceiling: a longer timeout is lowered to this
	SiteWait        = 600  // how long a needs = "site" check waits for health
	ChecksFile      = "checks.json"
	ChecksLock      = "checks.lock"
	tailLines       = 80
	tailChars       = 12_000
	reportMax       = 20_000_000 // bytes of JUnit XML read
	casesMax        = 100        // test cases kept per result
)

// Failed are the results that count as failed.
var Failed = []string{"failed", "timed out", "not run"}

// CheckTimeoutOf is check_timeout: the file's timeout, or the default, at most the ceiling.
func CheckTimeoutOf(c Check) int {
	t := c.Timeout
	if t == 0 {
		t = CheckTimeout
	}
	if t > CheckTimeoutMax {
		t = CheckTimeoutMax
	}
	return t
}

// ChecksSummary is one line: "test (required): ./test; lint: npm run lint" (TINYGUY_CHECKS).
func ChecksSummary(checks []Check) string {
	var parts []string
	for _, c := range checks {
		var tags []string
		if c.Required {
			tags = append(tags, "required")
		}
		if c.Needs == "site" {
			tags = append(tags, "needs the site")
		}
		t := ""
		if len(tags) > 0 {
			t = " (" + strings.Join(tags, ", ") + ")"
		}
		parts = append(parts, c.Name+t+": "+c.Run)
	}
	return strings.Join(parts, "; ")
}

// ChecksPrompt is what the copy's Claude is told about its checks (bin/claude-shell:
// --append-system-prompt).
func ChecksPrompt(copyName string, r Recipe) string {
	if len(r.Checks) == 0 {
		return ""
	}
	where := r.Dir + "/"
	if r.Dir == "." {
		where = "the top-level folder"
	}
	lines := []string{fmt.Sprintf("Tiny Guy: this copy (%s) has checks, from the [checks] tables of its .tinyguy.toml. "+
		"Each runs in %s with the copy's environment; exit 0 passes.", copyName, where)}
	var required []string
	for _, c := range r.Checks {
		var extra []string
		if c.Required {
			extra = append(extra, "required")
			required = append(required, c.Name)
		}
		if c.Needs == "site" {
			extra = append(extra, "needs the copy's site: it is started first")
		}
		if c.Report != "" {
			extra = append(extra, "JUnit report: "+c.Report)
		}
		t := ""
		if len(extra) > 0 {
			t = " (" + strings.Join(extra, "; ") + ")"
		}
		lines = append(lines, "- "+c.Name+t+": "+c.Run)
	}
	end := "No check is required."
	if len(required) > 0 {
		end = "Work in this copy counts as done only when every required check passes (" + strings.Join(required, ", ") + ")."
	}
	lines = append(lines, fmt.Sprintf("Run them with `dev check %s` (every check, in order) or `dev check %s <name>`: "+
		"the result is recorded and shown on the Tiny Guy dashboard. ", copyName, copyName)+end)
	return strings.Join(lines, "\n")
}

// checkEnv is check_env: the environment migrate gets (composeEnv), without needing the
// site's ports.
func checkEnv(home, copyName, copy string, r Recipe) map[string]string {
	if r.Kind == "compose" || r.Kind == "scripts" {
		env, _ := composeEnv(home, copyName, copy, r, false)
		return env
	}
	env := merged(osEnviron(), CopyEnv(home, copyName))
	if tok := DopplerToken(home, RepoOf(copy)); tok != "" {
		env["DOPPLER_TOKEN"] = tok
	}
	return env
}

// obj is a JSON object read back with its keys' order (a Python dict).
type obj = pyjson.Ordered

func newObj(kv ...any) *obj { return pyjson.NewOrdered(kv...) }

// with is {**o, k: v, ...}: a copy of o with these keys set.
func with(o *obj, kv ...any) *obj {
	out := newObj()
	if o != nil {
		for _, k := range o.Keys() {
			v, _ := o.Get(k)
			out.Set(k, v)
		}
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out.Set(kv[i].(string), kv[i+1])
	}
	return out
}

func getObj(o *obj, k string) *obj {
	if o == nil {
		return nil
	}
	v, _ := o.Get(k)
	x, _ := v.(*obj)
	return x
}

func getStr(o *obj, k string) string {
	if o == nil {
		return ""
	}
	v, _ := o.Get(k)
	s, _ := v.(string)
	return s
}

// ReadChecks is read_checks: the copy's last results: {"run": {...}, "results": {name: {...}}}.
func ReadChecks(sd string) *obj {
	text := readText(filepath.Join(sd, ChecksFile), 2_000_000)
	if text == "" {
		text = "{}"
	}
	v, err := LoadsJSON(text)
	d, _ := v.(*obj)
	if err != nil || d == nil {
		d = newObj()
	}
	if getObj(d, "results") == nil {
		d.Set("results", newObj())
	}
	if getObj(d, "run") == nil {
		d.Set("run", newObj())
	}
	return d
}

func writeChecks(sd string, d *obj) error {
	tmp := filepath.Join(sd, ChecksFile+".tmp")
	if err := os.WriteFile(tmp, []byte(pyjson.String(d)), 0o666); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(sd, ChecksFile))
}

// ChecksRunning says whether a run holds the copy's checks lock (the dashboard's job or
// `dev check`).
func ChecksRunning(sd string) bool {
	fd, err := syscall.Open(filepath.Join(sd, ChecksLock), syscall.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer syscall.Close(fd)
	err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
	return errors.Is(err, syscall.EWOULDBLOCK)
}

func isFailed(status any) bool {
	s, ok := status.(string)
	return ok && has(Failed, s)
}

// ChecksState is checks_state: the copy's checks with their last results, for the
// dashboard. brief (the copy list): names, which are required, which required ones
// failed, and what's running. r nil: detected.
func ChecksState(home, copyName string, r *Recipe, brief bool) *obj {
	copy := copyPath(home, copyName)
	if r == nil {
		x := Detect(copy)
		r = &x
	}
	sd := StateDir(home, copyName)
	d := ReadChecks(sd)
	running := ChecksRunning(sd)
	outChecks := []any{}
	failedRequired := []string{}
	results := getObj(d, "results")
	for _, c := range r.Checks {
		v, _ := results.Get(c.Name)
		var res any = v
		if ro, ok := v.(*obj); ok {
			if s := getStr(ro, "status"); (s == "running" || s == "waiting") && !running {
				ro = with(ro, "status", "stopped") // its run ended without finishing it
				res = ro
			}
			if st, _ := ro.Get("status"); c.Required && isFailed(st) {
				failedRequired = append(failedRequired, c.Name)
			}
		}
		var x *obj
		if brief {
			x = newObj("name", c.Name, "required", c.Required, "needs", c.Needs)
			if ro, ok := res.(*obj); ok {
				st, _ := ro.Get("status")
				fin, _ := ro.Get("finished")
				res = newObj("status", st, "finished", fin)
			} else {
				res = nil
			}
		} else {
			x = newObj("name", c.Name, "run", c.Run, "needs", c.Needs, "report", c.Report, "required", c.Required,
				"timeout", CheckTimeoutOf(c), "timeout_lowered", c.Timeout != 0 && c.Timeout > CheckTimeoutMax)
		}
		x.Set("result", res)
		outChecks = append(outChecks, x)
	}
	run := getObj(d, "run")
	if !running {
		run = with(run, "current", "")
	}
	current := ""
	if running {
		current = getStr(run, "current")
	}
	return newObj("checks", outChecks, "running", running, "current", current, "run", run,
		"failed_required", failedRequired, "error", r.Error)
}

// SiteAnswers is site_answers: does the site answer: 200-399 on its health path; without
// one, anything below 500. A variable: tests replace it.
var SiteAnswers = siteAnswers

func siteAnswers(port int, path string) bool {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	client := &http.Client{
		Timeout:       3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
	}
	p := path
	if p == "" {
		p = "/"
	}
	req, err := http.NewRequest("GET", "http://"+addr+"/", nil)
	if err != nil {
		return false
	}
	// The health path goes out as written, as http.client sends it (it's checked to be one
	// word starting with /); parsing it as a URL would refuse or re-encode some paths.
	if strings.HasPrefix(p, "//") {
		req.URL.Path = p // an Opaque starting with // would go out with the scheme in front
	} else {
		req.URL.Opaque = p
	}
	req.Host = addr
	req.Header.Set("User-Agent", "tinyguy-check")
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	if path != "" {
		return resp.StatusCode < 400
	}
	return resp.StatusCode < 500
}

// UnitState is a user unit's `systemctl --user is-active`. A variable: tests replace it.
var UnitState = func(unit string, env map[string]string) string {
	res, err := Run(Cmd{Args: []string{"systemctl", "--user", "is-active", unit}, Capture: true, Timeout: 20 * time.Second, Env: env})
	if err != nil {
		return ""
	}
	return pystr.Strip(string(res.Stdout))
}

// stopped is the run's stop (SIGTERM: the dashboard's Stop; Ctrl-C in a terminal).
var errStopped = errors.New("stopped")

// waitForSite starts the copy's site if it isn't running, and waits for its health path:
// "" once it answers, else why not.
func waitForSite(copyName string, r Recipe, env map[string]string, wait int, stop <-chan os.Signal) (string, error) {
	if r.Kind == "none" {
		return "it needs the site, and this repository isn't served", nil
	}
	port := env["PORT"]
	if !isDigits(port) {
		return "it needs the site, and the site has never been started: Start it once on the dashboard", nil
	}
	unit := "tinyguy-serve@" + copyName + ".service"
	switch UnitState(unit, env) {
	case "active", "activating", "reloading":
	default:
		say("starting the site (%s)", unit)
		Run(Cmd{Args: []string{"systemctl", "--user", "reset-failed", unit}, Capture: true, Env: env, Timeout: 20 * time.Second})
		Run(Cmd{Args: []string{"systemctl", "--user", "start", "--no-block", unit}, Capture: true, Env: env, Timeout: 20 * time.Second})
	}
	health := r.Health
	if health == "" {
		health = "/"
	}
	say("waiting for the site to answer %s", health)
	n, _ := strconv.Atoi(port)
	deadline := time.Now().Add(time.Duration(wait) * time.Second)
	for time.Now().Before(deadline) {
		if SiteAnswers(n, r.Health) {
			return "", nil
		}
		if UnitState(unit, env) == "failed" {
			return "the site failed to start (see its log)", nil
		}
		select {
		case <-stop:
			return "", errStopped
		default:
		}
		sleep(2 * time.Second)
	}
	return fmt.Sprintf("the site didn't answer %s within %d minutes", health, wait/60), nil
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// JUnitCases is junit_cases: a JUnit XML file -> {"total", "failed", "cases": [the failed
// ones, at most 100]}, or {"note": why it couldn't be read}. Every <testcase> counts; one
// with a <failure> or <error> failed.
func JUnitCases(path string) *obj {
	st, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return newObj("note", "the check didn't write its report")
	}
	if err == nil && st.Size() > reportMax {
		return newObj("note", fmt.Sprintf("the report is larger than %d MB", reportMax/1_000_000))
	}
	var root *xmlNode
	if err == nil {
		var f *os.File
		if f, err = os.Open(path); err == nil {
			root, err = parseXML(f)
			f.Close()
		}
	}
	if err != nil {
		return newObj("note", "the report isn't JUnit XML ("+pystr.Head(err.Error(), 200)+")")
	}
	if root.name != "testsuites" && root.name != "testsuite" && root.name != "testcase" {
		return newObj("note", "the report isn't JUnit XML (its top element is <"+root.name+">)")
	}
	total, failed := 0, 0
	cases := []any{}
	var walk func(n *xmlNode)
	walk = func(n *xmlNode) {
		if n.name == "testcase" {
			total++
			var bad *xmlNode
			for _, c := range n.children {
				if c.name == "failure" || c.name == "error" {
					bad = c
					break
				}
			}
			if bad != nil {
				failed++
				if len(cases) < casesMax {
					cases = append(cases, newObj("name", pystr.Head(n.attrs["name"], 300),
						"classname", pystr.Head(n.attrs["classname"], 300), "kind", bad.name,
						"message", pystr.Head(pystr.Strip(bad.attrs["message"]), 500),
						"text", pystr.Head(pystr.Strip(bad.text), 2000)))
				}
			}
		}
		for _, c := range n.children {
			walk(c)
		}
	}
	walk(root)
	return newObj("total", total, "failed", failed, "cases", cases)
}

// xmlNode is an element: its local name (the namespace dropped, as tag.rsplit("}")),
// attributes, the text before its first child (ElementTree's .text) and children.
type xmlNode struct {
	name     string
	attrs    map[string]string
	text     string
	children []*xmlNode
}

func parseXML(r io.Reader) (*xmlNode, error) {
	dec := xml.NewDecoder(r)
	var stack []*xmlNode
	var root *xmlNode
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if root != nil && len(stack) == 0 {
				return nil, errors.New("junk after document element")
			}
			n := &xmlNode{name: t.Name.Local, attrs: map[string]string{}}
			for _, a := range t.Attr {
				n.attrs[a.Name.Local] = a.Value
			}
			if len(stack) > 0 {
				p := stack[len(stack)-1]
				p.children = append(p.children, n)
			} else {
				root = n
			}
			stack = append(stack, n)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(stack) > 0 {
				n := stack[len(stack)-1]
				if len(n.children) == 0 {
					n.text += string(t)
				}
			} else if strings.TrimSpace(string(t)) != "" {
				if root == nil {
					return nil, errors.New("syntax error: line 1, column 0")
				}
				return nil, errors.New("junk after document element")
			}
		}
	}
	if root == nil {
		return nil, errors.New("no element found")
	}
	if len(stack) > 0 {
		return nil, errors.New("no element found")
	}
	return root, nil
}

func tail(log string) string {
	f, err := os.Open(log)
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	at := st.Size() - tailChars
	if at < 0 {
		at = 0
	}
	f.Seek(at, io.SeekStart)
	b, _ := io.ReadAll(f)
	lines := strings.Split(strings.ReplaceAll(decodeReplace(b), "\r\n", "\n"), "\n")
	if len(lines) > tailLines {
		lines = lines[len(lines)-tailLines:]
	}
	return strings.Join(lines, "\n")
}

// endGroup stops the check's process group: SIGTERM, then SIGKILL for what's left after
// grace.
func endGroup(pid int, done <-chan struct{}, grace time.Duration) {
	syscall.Kill(-pid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(grace):
	}
	syscall.Kill(-pid, syscall.SIGKILL)
	<-done
}

// follow copies the log to the runner's output as it grows (dev check in a terminal).
func follow(log string, done <-chan struct{}, finished chan<- struct{}) {
	defer close(finished)
	f, err := os.Open(log)
	if err != nil {
		return
	}
	defer f.Close()
	buf := make([]byte, 65536)
	for {
		n, _ := f.Read(buf)
		if n > 0 {
			Stdout.Write(buf[:n])
			continue
		}
		select {
		case <-done:
			return
		default:
			time.Sleep(200 * time.Millisecond)
		}
	}
}

func round1(x float64) float64 { return math.Round(x*10) / 10 }

// runCheck runs one check -> its result: {status, exit, duration, started, finished, tail,
// ...}. errStopped: the run was stopped while it ran (its group is stopped too).
func runCheck(c Check, copyName, copy string, r Recipe, env map[string]string, sd string, echo bool,
	save func(*obj), stop <-chan os.Signal) (*obj, error) {
	started := unixNow()
	res := newObj("status", "running", "run", c.Run, "needs", c.Needs, "started", started)
	if c.Needs == "site" {
		save(with(res, "status", "waiting", "note", "waiting for the site"))
		why, err := waitForSite(copyName, r, env, SiteWait, stop)
		if err != nil {
			return nil, err
		}
		if why != "" {
			say("%s: not run: %s", c.Name, why)
			return with(res, "status", "not run", "note", why, "finished", unixNow(), "duration", 0), nil
		}
		started = unixNow()
		res.Set("started", started)
	}
	save(res)
	work := filepath.Join(copy, r.Dir)
	report := ""
	if c.Report != "" {
		report = filepath.Join(work, c.Report)
		if isFile(report) || isSymlink(report) {
			os.Remove(report) // an earlier run's report is never shown
		}
	}
	timeout := CheckTimeoutOf(c)
	logs := filepath.Join(sd, "checks")
	os.Mkdir(logs, 0o777)
	log := filepath.Join(logs, pystr.Head(c.Name, 100)+".log")
	say("%s: %s   (in %s, at most %d s)", c.Name, c.Run, r.Dir, timeout)
	out, err := os.Create(log)
	if err != nil {
		return nil, err
	}
	devnull, _ := os.Open(os.DevNull)
	cmd := exec.Command(lookBash(env), "-lc", c.Run)
	cmd.Args[0] = "bash"
	cmd.Dir, cmd.Env = work, envList(env)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = devnull, out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		out.Close()
		devnull.Close()
		return nil, err
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	followDone := make(chan struct{})
	followFinished := make(chan struct{})
	if echo {
		go follow(log, followDone, followFinished)
	}
	timedOut, wasStopped := false, false
	timer := time.NewTimer(time.Duration(timeout) * time.Second)
	select {
	case <-done:
	case <-timer.C:
		timedOut = true
	case <-stop:
		wasStopped = true
	}
	timer.Stop()
	// the timeout, a stop, or what the check left running in its group
	grace := 10 * time.Second
	select {
	case <-done:
		grace = 0
	default:
	}
	endGroup(cmd.Process.Pid, done, grace)
	close(followDone)
	if echo {
		select {
		case <-followFinished:
		case <-time.After(5 * time.Second):
		}
	}
	out.Close()
	devnull.Close()
	if wasStopped {
		return nil, errStopped
	}
	finished := unixNow()
	code := exitCode(cmd.ProcessState)
	status := "failed"
	switch {
	case timedOut:
		status = "timed out"
	case code == 0:
		status = "passed"
	}
	var exit any = code
	if timedOut {
		exit = nil
	}
	o := with(res, "status", status, "exit", exit, "finished", finished, "duration", round1(finished-started),
		"timeout", timeout, "tail", tail(log))
	if timedOut {
		o.Set("note", fmt.Sprintf("timed out after %d s: Tiny Guy stopped it and everything it started", timeout))
	}
	if report != "" {
		o.Set("report", with(newObj("path", c.Report), flatten(JUnitCases(report))...))
	}
	extra := ""
	if status == "failed" {
		extra = fmt.Sprintf(" (exit %d)", code)
	}
	say("%s: %s%s, %s s", c.Name, status, extra, pystr.Str(round1(finished-started)))
	return o, nil
}

func flatten(o *obj) []any {
	var out []any
	for _, k := range o.Keys() {
		v, _ := o.Get(k)
		out = append(out, k, v)
	}
	return out
}

func lookBash(env map[string]string) string {
	if p := lookPath("bash", env["PATH"]); p != "" {
		return p
	}
	if p := which("bash"); p != "" {
		return p
	}
	return "/bin/bash"
}

// stopMu: one run at a time in this process hears SIGTERM and Ctrl-C.
var stopMu sync.Mutex

// RunChecks is check: the copy's checks (or only those named), one at a time, in the
// file's order. 0 when all of them passed, 1 when one didn't, 130 when the run was stopped.
func RunChecks(copyName string, only []string, echo bool) (int, error) {
	home := Home()
	copy := copyPath(home, copyName)
	if !isDir(filepath.Join(copy, ".git")) {
		return 0, exitf("No copy at %s.", copy)
	}
	r := Detect(copy)
	if r.Error != "" {
		return 0, exitf("%s: %s", RecipeFile, r.Error)
	}
	if len(r.Checks) == 0 {
		return 0, exitf("This repository has no checks ([checks] in %s).", RecipeFile)
	}
	var names, unknown []string
	for _, c := range r.Checks {
		names = append(names, c.Name)
	}
	for _, n := range only {
		if !has(names, n) {
			unknown = append(unknown, n)
		}
	}
	if len(unknown) > 0 {
		return 0, exitf("No check called %s (its checks: %s).", strings.Join(unknown, ", "), strings.Join(names, ", "))
	}
	var sel []Check
	for _, c := range r.Checks {
		if len(only) == 0 || has(only, c.Name) {
			sel = append(sel, c)
		}
	}
	sd := StateDir(home, copyName)
	if err := os.MkdirAll(sd, 0o777); err != nil {
		return 0, err
	}
	lock, err := syscall.Open(filepath.Join(sd, ChecksLock), syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return 0, err
	}
	if err := syscall.Flock(lock, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		syscall.Close(lock)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return 0, exitf("Checks are already running for this copy.")
		}
		return 0, err
	}
	stopMu.Lock()
	stop := make(chan os.Signal, 2)
	signal.Notify(stop, syscall.SIGTERM, os.Interrupt)
	defer func() {
		signal.Stop(stop)
		stopMu.Unlock()
	}()
	env := checkEnv(home, copyName, copy, r)
	state := ReadChecks(sd)
	results := getObj(state, "results")
	before := map[string]any{}
	hadBefore := map[string]bool{}
	selNames := []string{}
	for _, c := range sel {
		v, ok := results.Get(c.Name)
		before[c.Name], hadBefore[c.Name] = v, ok
		selNames = append(selNames, c.Name)
	}
	run := newObj("started", unixNow(), "names", selNames, "current", "", "finished", nil, "stopped", false)
	state.Set("run", run)
	for _, c := range sel {
		results.Set(c.Name, newObj("status", "waiting", "run", c.Run))
	}
	writeChecks(sd, state)

	var failed []string
	current := ""
	stopped := false
	for _, c := range sel {
		select {
		case <-stop:
			stopped = true
		default:
		}
		if stopped {
			break
		}
		current = c.Name
		run.Set("current", c.Name)
		name := c.Name
		save := func(res *obj) {
			results.Set(name, res)
			writeChecks(sd, state)
		}
		res, err := runCheck(c, copyName, copy, r, env, sd, echo, save, stop)
		if errors.Is(err, errStopped) {
			stopped = true
			break
		}
		if err != nil {
			run.Set("current", "")
			run.Set("finished", unixNow())
			writeChecks(sd, state)
			syscall.Close(lock)
			return 0, err
		}
		save(res)
		if getStr(res, "status") != "passed" {
			failed = append(failed, c.Name)
		}
	}
	if !stopped {
		current = ""
	}
	if stopped {
		// A stopped run leaves the checks it didn't finish as they were before it.
		if current != "" {
			say("stopped at %s", current)
		} else {
			say("stopped")
		}
		for _, name := range selNames {
			v, _ := results.Get(name)
			if s := getStr(asObj(v), "status"); s == "waiting" || s == "running" {
				if !hadBefore[name] || before[name] == nil {
					results.Delete(name)
				} else {
					results.Set(name, before[name])
				}
			}
		}
		run.Set("stopped", true)
		run.Set("stopped_at", current)
	}
	run.Set("current", "")
	run.Set("finished", unixNow())
	writeChecks(sd, state)
	syscall.Close(lock)
	if stopped {
		return 130, nil
	}
	if len(failed) == 0 {
		say("all passed")
		return 0, nil
	}
	say("failed: %s", strings.Join(failed, ", "))
	return 1, nil
}

func asObj(v any) *obj { x, _ := v.(*obj); return x }

// LoadsJSON is json.loads with objects as *pyjson.Ordered (their keys' order kept) and
// numbers as json.Number, so what's read back is written the same way.
func LoadsJSON(text string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	v, err := decodeJSONValue(dec)
	if err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("Extra data")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("Extra data")
	}
	return v, nil
}

func decodeJSONValue(dec *json.Decoder) (any, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	d, ok := t.(json.Delim)
	if !ok {
		return t, nil
	}
	switch d {
	case '{':
		o := newObj()
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return nil, err
			}
			v, err := decodeJSONValue(dec)
			if err != nil {
				return nil, err
			}
			o.Set(kt.(string), v)
		}
		_, err := dec.Token()
		return o, err
	case '[':
		out := []any{}
		for dec.More() {
			v, err := decodeJSONValue(dec)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		_, err := dec.Token()
		return out, err
	}
	return nil, errors.New("unexpected " + d.String())
}
