// API v1, the coding agents in a copy's agent terminal (tests/test_api_v1_agents.py). The
// first tests check the API's side against a fake helper (what it sends, what it refuses
// before asking, what it answers). The full-stack ones (the Python's AgentsCase tests) run
// through Dispatch to the real account helper (internal/helper/agentops) with a fake tmux
// and a fake clock; with tmux installed, one test types into a real tmux window (the
// Python's RealTmuxTests).
package apiv1_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/apiv1"
	"github.com/treehousetim/tinyguy/internal/apiv1/apiv1test"
	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/helper/agentops"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/users"
)

const (
	agentsPAT   = "pat@example.com"
	agentsADMIN = "boss@example.com"
)

type agentsAPI struct {
	tb     *apiv1test.Backend
	tok    map[string]string
	answer func(p map[string]any) map[string]any
}

func newAgentsAPI(t *testing.T) *agentsAPI {
	a := &agentsAPI{}
	a.answer = func(p map[string]any) map[string]any { return map[string]any{"ok": true} }
	a.tb = apiv1test.New(func(p map[string]any) map[string]any { return a.answer(p) }).Install()
	t.Cleanup(a.tb.Uninstall)
	a.tb.AddPerson(agentsPAT, "", "", "pat")
	a.tb.AddPerson(agentsADMIN, "admin", "", "boss")
	a.tok = map[string]string{agentsPAT: a.tb.Token(agentsPAT, nil, "", "", 0),
		agentsADMIN: a.tb.Token(agentsADMIN, nil, "", "admin", 0)}
	return a
}

func (a *agentsAPI) call(t *testing.T, method, path string, body any, who, actAs string) (int, map[string]any) {
	t.Helper()
	if who == "" {
		who = agentsPAT
	}
	h := apiv1test.Bearer(a.tok[who])
	if actAs != "" {
		h.Set("Act-As", actAs)
	}
	var raw []byte
	if body != nil {
		raw = pyjson.MustDumps(body, pyjson.Default)
	}
	st, out := apiv1.Dispatch(method, "/api/v1"+path, h, raw)
	return st, asJSON(t, out)
}

func (a *agentsAPI) calls() []map[string]any {
	var out []map[string]any
	for _, c := range a.tb.Calls() {
		if c["op"] != "api_token_check" {
			out = append(out, c)
		}
	}
	return out
}

func TestAgentsList(t *testing.T) {
	a := newAgentsAPI(t)
	a.answer = func(p map[string]any) map[string]any {
		return j(`{"ok": true, "agents": [
		  {"agent": "claude", "installed": true, "running": true, "quiet_for_seconds": 30},
		  {"agent": "codex", "installed": false, "running": false, "quiet_for_seconds": null},
		  {"agent": "agy", "installed": 1, "running": 0}]}`)
	}
	st, out := a.call(t, "GET", "/copies/web/agents", nil, "", "")
	want := map[string]any{"items": []any{
		map[string]any{"agent": "claude", "installed": true, "running": true, "quiet_for_seconds": 30.0},
		map[string]any{"agent": "codex", "installed": false, "running": false, "quiet_for_seconds": nil},
		map[string]any{"agent": "agy", "installed": true, "running": false, "quiet_for_seconds": nil}}}
	if st != 200 || !reflect.DeepEqual(out, want) {
		t.Fatal(st, out)
	}
	c := a.calls()
	if !reflect.DeepEqual(c[len(c)-1], map[string]any{"op": "agent_list", "name": "web", "login": agentsPAT,
		"actor": agentsPAT, "role": "member"}) {
		t.Fatal(c[len(c)-1])
	}
}

func TestAgentsNotOnTheirList(t *testing.T) {
	a := newAgentsAPI(t)
	a.answer = func(map[string]any) map[string]any {
		return map[string]any{"ok": false, "error": "you have no copy or group called nope"}
	}
	st, out := a.call(t, "GET", "/copies/nope/agents", nil, "", "")
	if st != 400 || errCode(t, out) != "refused" {
		t.Fatal(st, out)
	}
}

func TestAgentStartStop(t *testing.T) {
	a := newAgentsAPI(t)
	a.answer = func(p map[string]any) map[string]any { return map[string]any{"ok": true, "started": true} }
	st, out := a.call(t, "POST", "/copies/web/agents/agy", map[string]any{"action": "start"}, "", "")
	if st != 200 || !reflect.DeepEqual(out, map[string]any{"agent": "agy", "running": true, "started": true}) {
		t.Fatal(st, out)
	}
	c := a.calls()
	if last := c[len(c)-1]; last["op"] != "agent_start" || last["agent"] != "agy" || last["name"] != "web" {
		t.Fatal(last)
	}
	a.answer = func(p map[string]any) map[string]any { return map[string]any{"ok": true} }
	_, out = a.call(t, "POST", "/copies/web/agents/claude", map[string]any{"action": "start"}, "", "")
	if out["started"] != false {
		t.Fatal(out)
	}
	st, out = a.call(t, "POST", "/copies/web/agents/codex", map[string]any{"action": "stop"}, "", "")
	if st != 200 || !reflect.DeepEqual(out, map[string]any{"agent": "codex", "running": false}) {
		t.Fatal(st, out)
	}
	c = a.calls()
	if c[len(c)-1]["op"] != "agents_close" {
		t.Fatal(c[len(c)-1])
	}
}

func TestAgentsNeedTheAgentsScope(t *testing.T) {
	a := newAgentsAPI(t)
	tok := a.tb.Token(agentsPAT, []string{"read"}, "ro", "", 0)
	st, out := apiv1.Dispatch("POST", "/api/v1/copies/web/agents/claude", apiv1test.Bearer(tok), []byte(`{"action": "start"}`))
	if st != 403 || errCode(t, out) != "forbidden" {
		t.Fatal(st)
	}
	if c := a.calls(); len(c) != 0 {
		t.Fatal(c)
	}
}

func TestAgentStartRefusals(t *testing.T) {
	a := newAgentsAPI(t)
	for _, c := range []struct {
		path string
		body map[string]any
		code string
	}{
		{"/copies/web/agents/bash", map[string]any{"action": "start"}, "not_found"},
		{"/copies/web/agents/claude", map[string]any{"action": "restart"}, "bad_request"},
		{"/copies/web/agents/claude", map[string]any{}, "bad_request"},
		{"/copies/web/agents/claude", map[string]any{"action": "start", "x": 1}, "bad_request"},
	} {
		if _, out := a.call(t, "POST", c.path, c.body, "", ""); errCode(t, out) != c.code {
			t.Errorf("%s %v: %v", c.path, c.body, out)
		}
	}
	_, out := a.call(t, "POST", "/copies/web/agents/bash", map[string]any{"action": "start"}, "", "")
	if m := errMessage(t, out); m != "'bash' isn't an agent. The agents: claude, codex, grok, agy." {
		t.Fatalf("%q", m)
	}
	if c := a.calls(); len(c) != 0 {
		t.Fatal(c)
	}
}

func TestAgentScreen(t *testing.T) {
	a := newAgentsAPI(t)
	a.answer = func(p map[string]any) map[string]any {
		return j(`{"ok": true, "screen": "\u001b[1;32mgreen\u001b[0m \u001b]0;title\u0007done\r", "quiet_for_seconds": 5}`)
	}
	st, out := a.call(t, "GET", "/copies/web/agents/claude/screen?lines=3", nil, "", "")
	if st != 200 || !reflect.DeepEqual(out, map[string]any{"agent": "claude", "screen": "green done", "quiet_for_seconds": 5.0}) {
		t.Fatal(st, out)
	}
	c := a.calls()
	if last := c[len(c)-1]; last["op"] != "agent_screen" || last["lines"] != int64(3) {
		t.Fatal(last)
	}
	a.call(t, "GET", "/copies/web/agents/claude/screen", nil, "", "")
	c = a.calls()
	if c[len(c)-1]["lines"] != int64(80) {
		t.Fatal(c[len(c)-1])
	}
	before := len(a.calls())
	for _, lines := range []string{"0", "2001", "x", "-1"} {
		if _, out := a.call(t, "GET", "/copies/web/agents/claude/screen?lines="+lines, nil, "", ""); errCode(t, out) != "bad_request" {
			t.Errorf("%s: %v", lines, out)
		}
	}
	if len(a.calls()) != before {
		t.Fatal("the helper was asked")
	}
}

func TestAgentPrompt(t *testing.T) {
	a := newAgentsAPI(t)
	a.answer = func(p map[string]any) map[string]any {
		return map[string]any{"ok": true, "quiet": true, "screen": "> hello\x1b[0m"}
	}
	st, out := a.call(t, "POST", "/copies/web/agents/claude/prompt", map[string]any{"text": "fix the\ntests"}, "", "")
	if st != 200 || !reflect.DeepEqual(out, map[string]any{"sent": true, "quiet": true}) {
		t.Fatal(st, out)
	}
	c := a.calls()
	last := c[len(c)-1]
	if last["op"] != "agent_prompt" || last["text"] != "fix the\ntests" || last["wait"] != int64(0) || last["lines"] != int64(80) {
		t.Fatal(last)
	}
	_, out = a.call(t, "POST", "/copies/web/agents/claude/prompt", map[string]any{"text": "hello", "wait": 120, "lines": 7}, "", "")
	if !reflect.DeepEqual(out, map[string]any{"sent": true, "quiet": true, "screen": "> hello"}) {
		t.Fatal(out)
	}
}

func TestAgentPromptActingAsThePerson(t *testing.T) {
	a := newAgentsAPI(t)
	st, out := a.call(t, "POST", "/copies/web/agents/claude/prompt", map[string]any{"text": "the secret is hunter2"},
		agentsADMIN, agentsPAT)
	if st != 200 || !reflect.DeepEqual(out, map[string]any{"sent": true, "quiet": false, "acting_as": agentsPAT}) {
		t.Fatal(st, out)
	}
	c := a.calls()
	if c[len(c)-1]["login"] != agentsPAT {
		t.Fatal(c[len(c)-1])
	}
	found := false
	for _, line := range a.tb.Audits() {
		if strings.HasPrefix(line, "as="+agentsPAT+" op=agent_prompt name=web by="+agentsADMIN) {
			found = true
		}
		if strings.Contains(line, "hunter2") {
			t.Fatal("the prompt's text in the record")
		}
	}
	if !found {
		t.Fatal(a.tb.Audits())
	}
}

func TestAgentPromptRefusals(t *testing.T) {
	a := newAgentsAPI(t)
	for _, body := range []string{`{}`, `{"text": ""}`, `{"text": "  "}`, `{"text": 5}`, `{"text": "` + strings.Repeat("x", 16001) + `"}`,
		`{"text": "hi", "wait": 601}`, `{"text": "hi", "wait": -1}`, `{"text": "hi", "wait": true}`,
		`{"text": "hi", "wait": 1.5}`, `{"text": "hi", "lines": 0}`, `{"text": "hi", "enter": false}`,
		`{"text": "hi", "wait": "5"}`} {
		st, out := apiv1.Dispatch("POST", "/api/v1/copies/web/agents/claude/prompt", apiv1test.Bearer(a.tok[agentsPAT]), []byte(body))
		if st != 400 || errCode(t, out) != "bad_request" {
			t.Errorf("%.60s: %d %v", body, st, asJSON(t, out))
		}
	}
	_, out := a.call(t, "POST", "/copies/web/agents/claude/prompt", map[string]any{"text": "hi", "lines": 0}, "", "")
	if m := errMessage(t, out); m != "lines must be a number from 1 to 2000" {
		t.Fatalf("%q", m)
	}
	if c := a.calls(); len(c) != 0 {
		t.Fatal(c)
	}
	if _, out := a.call(t, "POST", "/copies/web/agents/gemini/prompt", map[string]any{"text": "hi"}, "", ""); errCode(t, out) != "not_found" {
		t.Fatal(out)
	}
}

func TestAgentRoutesRegistered(t *testing.T) {
	type sm struct{ scope, mcp string }
	mine := map[string]sm{}
	for _, r := range apiv1.Routes() {
		if strings.Contains(r.Path, "/agents") {
			mine[r.Method+" "+r.Path] = sm{r.Scope, r.MCP}
		}
	}
	want := map[string]sm{
		"GET /copies/{name}/agents":                 {"read", "list_agents"},
		"POST /copies/{name}/agents/{agent}":        {"agents", "start_stop_agent"},
		"POST /copies/{name}/agents/{agent}/prompt": {"agents", "prompt_agent"},
		"GET /copies/{name}/agents/{agent}/screen":  {"read", "read_agent_screen"},
	}
	if !reflect.DeepEqual(mine, want) {
		t.Fatal(mine)
	}
}

func TestRouteOrder(t *testing.T) {
	// The registry's order is the Python's import order: the framework's, copies, sites, agents, the chat import
	// (the OpenAPI document and tools/list follow it).
	var tools []string
	for _, r := range apiv1.Routes() {
		tools = append(tools, r.MCP)
	}
	want := []string{"whoami", "get_job", "list_copies", "get_copy", "create_copy", "remove_copy", "get_status",
		"list_branches", "create_branch", "checkout", "pull", "update_copy", "send_to_github", "set_note", "get_site", "set_site", "get_logs", "migrate",
		"reset_data", "get_checks", "run_checks", "get_errors", "get_remote_control", "list_remote_control",
		"set_remote_control", "list_agents", "start_stop_agent", "prompt_agent", "read_agent_screen",
		"import_chat_history", "resume_chat", "identify"}
	if !reflect.DeepEqual(tools, want) {
		t.Fatal(tools)
	}
}

// ------------------------------------------------------------------ the full stack

const agentsText = "# This machine\ndomain = \"example.com\"\n\n[dns]\nprovider = \"digitalocean\"\n"

// stackHelper is the Python's HelperCase: a machine config, pat (active) and boss (an
// admin), a helper with the agents' ops, pat's list.
type stackHelper struct {
	t      *testing.T
	root   string
	conf   string
	h      *helper.Helper
	audits []string
}

func newStackHelper(t *testing.T, conf string) *stackHelper {
	root := t.TempDir()
	f := &stackHelper{t: t, root: root, conf: filepath.Join(root, "config.toml")}
	if err := os.WriteFile(f.conf, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	reg := &users.Registry{Path: filepath.Join(root, "users.json"), Users: []*users.User{
		{Login: agentsPAT, Unix: "pat", Role: "member", Status: "active"},
		{Login: agentsADMIN, Unix: "boss", Role: "admin", Status: "active"}}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	h := helper.New()
	h.LoadConfig = func() (*config.Config, error) {
		return config.LoadWith(config.LoadOptions{Path: f.conf, CatalogD: filepath.Join(root, "catalog.d")})
	}
	h.RegistryPath = reg.Path
	h.AgentsState, h.AgentsVersions = filepath.Join(root, "agents.json"), filepath.Join(root, "agents-versions.json")
	h.ListsDir, h.CatalogD = filepath.Join(root, "lists"), filepath.Join(root, "catalog.d")
	h.HomeOf = func(string) (string, error) { return filepath.Join(root, "home"), nil }
	f.h = h
	t.Cleanup(audit.Capture(func(l string) { f.audits = append(f.audits, l) }))
	savedExists, savedNPM := agentops.AccountExists, agents.NPMPrefix
	agentops.AccountExists = func(string) bool { return true }
	agents.NPMPrefix = filepath.Join(root, "npm") // no machine install: codex isn't installed
	t.Cleanup(func() { agentops.AccountExists, agents.NPMPrefix = savedExists, savedNPM })
	return f
}

// give is unix's list: a copy of acme/<name> for each name.
func (f *stackHelper) give(unix string, names ...string) {
	l := lists.PersonalList{Unix: unix}
	for _, n := range names {
		l.Copies = append(l.Copies, config.Project{Name: n, Repo: "acme/" + n, Label: n})
	}
	if _, err := lists.Save(l, f.h.ListsDir); err != nil {
		f.t.Fatal(err)
	}
}

// answer is h.handle(payload) as the socket gives it: a refusal is {"ok": false, "error": …}.
func (f *stackHelper) answer(p map[string]any) (map[string]any, error) {
	resp, err := f.h.Handle(helper.Request(p))
	if r, ok := refused.As(err); ok {
		return map[string]any{"ok": false, "error": r.Msg}, nil
	}
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(pyjson.MustDumps(resp, pyjson.Default)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	return m, nil
}

// stackTmux is a person's tmux server: sessions of windows, each with a screen. A window
// given work changes its screen on each of that many looks after Enter, then stays the same.
type stackWindow struct {
	screen   string
	activity int64
	work     int
	endless  bool
	left     int
	typed    string
}

type stackTmux struct {
	sessions map[string]map[string]*stackWindow
	order    map[string][]string
	calls    [][]string
	stdin    []string
	buffers  map[string]string
	// before runs ahead of each call (a test's hook).
	before func(args []string)
}

func (x *stackTmux) window(session, name, screen string, activity int64, work int, endless bool) {
	if x.sessions[session] == nil {
		x.sessions[session] = map[string]*stackWindow{}
	}
	if _, ok := x.sessions[session][name]; !ok {
		x.order[session] = append(x.order[session], name)
	}
	x.sessions[session][name] = &stackWindow{screen: screen, activity: activity, work: work, endless: endless}
}

func after(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func (x *stackTmux) run(args []string, stdin *string) person.Result {
	if x.before != nil {
		x.before(args)
	}
	x.calls = append(x.calls, args)
	in := ""
	if stdin != nil {
		in = *stdin
	}
	x.stdin = append(x.stdin, in)
	ok := func(out string) person.Result { return person.Result{Code: 0, Stdout: out} }
	bad := person.Result{Code: 1, Stderr: "can't find session"}
	switch args[0] {
	case "list-sessions":
		if len(x.sessions) == 0 {
			return bad
		}
		var b strings.Builder
		for s := range x.sessions {
			b.WriteString(s + "\n")
		}
		return ok(b.String())
	case "list-windows":
		s := strings.TrimPrefix(after(args, "-t"), "=")
		ws, has := x.sessions[s]
		if !has {
			return bad
		}
		var b strings.Builder
		for _, n := range x.order[s] {
			b.WriteString(n + "\t" + pyjson.String(ws[n].activity) + "\n")
		}
		return ok(b.String())
	case "capture-pane", "paste-buffer", "send-keys":
		s, n, _ := strings.Cut(after(args, "-t"), ":")
		w := x.sessions[strings.TrimPrefix(s, "=")][strings.TrimPrefix(n, "=")]
		if w == nil {
			return bad
		}
		switch args[0] {
		case "paste-buffer":
			buf := after(args, "-b")
			w.typed += x.buffers[buf]
			delete(x.buffers, buf)
			return ok("")
		case "send-keys":
			w.screen += "\n> " + w.typed
			w.typed, w.left = "", w.work
			return ok("")
		}
		if w.left > 0 || w.endless { // the agent at work: its screen changes each look
			w.left--
			w.screen += "\n."
		}
		if after(args, "-S") != "" {
			return ok(w.screen + "\n\n\n")
		}
		return ok(w.screen)
	case "load-buffer":
		x.buffers[after(args, "-b")] = in
		return ok("")
	case "delete-buffer":
		delete(x.buffers, after(args, "-b"))
		return ok("")
	}
	panic("unexpected tmux " + strings.Join(args, " "))
}

// stack is the Python's AgentsCase: the API in front of the real helper, pat's copies web
// and api cloned, agy and codex turned on, a fake tmux and clock.
type stack struct {
	*stackHelper
	api   *agentsAPI
	tmux  *stackTmux
	runs  [][]string
	clock float64
}

func newStack(t *testing.T) *stack {
	f := &stack{stackHelper: newStackHelper(t, agentsText+"\n[agents]\nagy = true\ncodex = true\n"),
		tmux:  &stackTmux{sessions: map[string]map[string]*stackWindow{}, order: map[string][]string{}, buffers: map[string]string{}},
		clock: 100}
	f.give("pat", "web", "api")
	savedClock, savedSleep, savedNow, savedLinger := agentops.Clock, agentops.Sleep, agentops.Now, agentops.Linger
	t.Cleanup(func() {
		agentops.Clock, agentops.Sleep, agentops.Now, agentops.Linger = savedClock, savedSleep, savedNow, savedLinger
	})
	agentops.Clock = func() float64 { return f.clock }
	agentops.Sleep = func(d time.Duration) { f.clock += d.Seconds() }
	agentops.Now = func() int64 { return 1_000_030 }
	agentops.Linger = func(*helper.Helper, *users.User) error { return nil }
	savedAs, savedRun := person.AsUser, person.RunAs
	t.Cleanup(func() { person.AsUser, person.RunAs = savedAs, savedRun })
	person.AsUser = func(unix string, args []string, o person.Opts) (person.Result, error) {
		if unix != "pat" {
			t.Fatalf("as %s", unix)
		}
		if args[0] == "tmux" {
			return f.tmux.run(args[1:], o.Stdin), nil
		}
		f.runs = append(f.runs, args)
		for i, a := range args {
			if a == "start" && i > 0 && strings.HasSuffix(args[i-1], "bin/agent-window") {
				aw := args[i-1:]
				f.tmux.window(aw[2], aw[5], "", 1_000_000, 0, false)
			}
		}
		return person.Result{Code: 0}, nil
	}
	// The copies web and api are cloned (a .git folder); a person's own agent program is there.
	person.RunAs = func(unix, fn string, args []any, timeout time.Duration) (json.RawMessage, error) {
		if fn == "provision.u_kinds" {
			out := []string{}
			for _, p := range args[0].([]string) {
				if strings.HasSuffix(p, "/projects/web/.git") || strings.HasSuffix(p, "/projects/api/.git") ||
					strings.HasSuffix(p, "/projects/web") || strings.HasSuffix(p, "/projects/api") {
					out = append(out, "dir")
				} else if strings.Contains(p, "/projects/") {
					out = append(out, "")
				} else {
					out = append(out, "file")
				}
			}
			return json.Marshal(out)
		}
		return person.Inline(unix, fn, args, timeout)
	}
	f.api = newAgentsAPI(t)
	f.api.tb.Fake = f.answer
	return f
}

func (f *stack) lastAudit() string {
	if len(f.audits) == 0 {
		return ""
	}
	return f.audits[len(f.audits)-1]
}

func TestStackListTurnedOnAgentsWithRunningAndQuiet(t *testing.T) {
	f := newStack(t)
	f.tmux.window("claude-web", "claude", "", 1_000_000, 0, false)
	f.tmux.window("claude-web", "shell-x", "", 1_000_000, 0, false) // not an agent's window
	st, out := f.api.call(t, "GET", "/copies/web/agents", nil, "", "")
	want := map[string]any{"items": []any{
		map[string]any{"agent": "claude", "installed": true, "running": true, "quiet_for_seconds": 30.0},
		map[string]any{"agent": "codex", "installed": false, "running": false, "quiet_for_seconds": nil},
		map[string]any{"agent": "agy", "installed": true, "running": false, "quiet_for_seconds": nil}}}
	if st != 200 || !reflect.DeepEqual(out, want) {
		t.Fatal(st, out)
	}
	c := f.api.calls()
	if !reflect.DeepEqual(c[len(c)-1], map[string]any{"op": "agent_list", "name": "web", "login": agentsPAT,
		"actor": agentsPAT, "role": "member"}) {
		t.Fatal(c[len(c)-1])
	}
	// The terminal not running: none of them is.
	f.tmux.sessions = map[string]map[string]*stackWindow{}
	_, out = f.api.call(t, "GET", "/copies/web/agents", nil, "", "")
	for _, a := range out["items"].([]any) {
		if a.(map[string]any)["running"] != false {
			t.Fatal(out)
		}
	}
	// Not on their list: the helper's refusal.
	if st, out := f.api.call(t, "GET", "/copies/nope/agents", nil, "", ""); st != 400 || errCode(t, out) != "refused" {
		t.Fatal(st, out)
	}
}

func TestStackStartWithATmuxServerRunning(t *testing.T) {
	f := newStack(t)
	f.tmux.window("claude-api", "claude", "", 1_000_000, 0, false)
	st, out := f.api.call(t, "POST", "/copies/web/agents/agy", map[string]any{"action": "start"}, "", "")
	if st != 200 || !reflect.DeepEqual(out, map[string]any{"agent": "agy", "running": true, "started": true}) {
		t.Fatal(st, out)
	}
	args := f.runs[len(f.runs)-1]
	if !strings.HasSuffix(args[0], "bin/agent-window") ||
		!reflect.DeepEqual(args[1:], []string{"start", "claude-web", filepath.Join(f.root, "home", "projects", "web"), "web", "agy"}) {
		t.Fatal(args)
	}
	if f.tmux.sessions["claude-web"]["agy"] == nil || f.lastAudit() != "agents start agy session=claude-web by="+agentsPAT {
		t.Fatal(f.audits)
	}
}

func TestStackStartWithoutATmuxServerUsesTheirSystemd(t *testing.T) {
	f := newStack(t)
	f.api.call(t, "POST", "/copies/web/agents/claude", map[string]any{"action": "start"}, "", "")
	args := f.runs[len(f.runs)-1]
	if !reflect.DeepEqual(args[:3], []string{"bash", "-c", agentops.AgentTmuxServer}) || !strings.HasSuffix(args[4], "bin/agent-window") {
		t.Fatal(args)
	}
}

func TestStackStartWhenRunningChangesNothing(t *testing.T) {
	f := newStack(t)
	f.tmux.window("claude-web", "claude", "", 1_000_000, 0, false)
	_, out := f.api.call(t, "POST", "/copies/web/agents/claude", map[string]any{"action": "start"}, "", "")
	if out["started"] != false || len(f.runs) != 0 {
		t.Fatal(out, f.runs)
	}
}

func TestStackStopIsAgentsClose(t *testing.T) {
	f := newStack(t)
	f.tmux.window("claude-web", "codex", "", 1_000_000, 0, false)
	_, out := f.api.call(t, "POST", "/copies/web/agents/codex", map[string]any{"action": "stop"}, "", "")
	if !reflect.DeepEqual(out, map[string]any{"agent": "codex", "running": false}) {
		t.Fatal(out)
	}
	c := f.api.calls()
	if c[len(c)-1]["op"] != "agents_close" || !reflect.DeepEqual(f.runs[len(f.runs)-1][1:], []string{"stop", "claude-web", "codex"}) {
		t.Fatal(c[len(c)-1], f.runs)
	}
}

func TestStackStartRefusals(t *testing.T) {
	f := newStack(t)
	for _, c := range []struct {
		path string
		body map[string]any
		code string
	}{
		{"/copies/web/agents/grok", map[string]any{"action": "start"}, "refused"}, // off here
		{"/copies/nope/agents/claude", map[string]any{"action": "start"}, "refused"},
	} {
		if _, out := f.api.call(t, "POST", c.path, c.body, "", ""); errCode(t, out) != c.code {
			t.Errorf("%s: %v", c.path, out)
		}
	}
	if len(f.runs) != 0 {
		t.Fatal(f.runs)
	}
	// A copy not cloned.
	f.give("pat", "web", "fresh")
	_, out := f.api.call(t, "POST", "/copies/fresh/agents/claude", map[string]any{"action": "start"}, "", "")
	if m := errMessage(t, out); !strings.Contains(m, "no copy of fresh yet") {
		t.Fatalf("%q", m)
	}
}

func TestStackScreen(t *testing.T) {
	f := newStack(t)
	_, out := f.api.call(t, "GET", "/copies/web/agents/claude/screen", nil, "", "")
	if errCode(t, out) != "refused" || !strings.Contains(errMessage(t, out), "start it first") {
		t.Fatal(out) // not running
	}
	var rows []string
	for i := 0; i < 10; i++ {
		rows = append(rows, "row "+pyjson.String(i)+"  ")
	}
	f.tmux.window("claude-web", "claude", strings.Join(rows, "\n"), 1_000_025, 0, false)
	_, out = f.api.call(t, "GET", "/copies/web/agents/claude/screen?lines=3", nil, "", "")
	if !reflect.DeepEqual(out, map[string]any{"agent": "claude", "screen": "row 7\nrow 8\nrow 9", "quiet_for_seconds": 5.0}) {
		t.Fatal(out)
	}
	var capture []string
	for _, c := range f.tmux.calls {
		switch c[0] {
		case "capture-pane":
			capture = c
		case "send-keys", "paste-buffer", "load-buffer":
			t.Fatal("typed", c)
		}
	}
	if !reflect.DeepEqual(capture, []string{"capture-pane", "-p", "-J", "-t", "=claude-web:=claude", "-S", "-3"}) {
		t.Fatal(capture)
	}
	// 80 lines by default.
	rows = nil
	for i := 0; i < 100; i++ {
		rows = append(rows, pyjson.String(i))
	}
	f.tmux.window("claude-web", "claude", strings.Join(rows, "\n"), 1_000_000, 0, false)
	_, out = f.api.call(t, "GET", "/copies/web/agents/claude/screen", nil, "", "")
	if got := strings.Split(out["screen"].(string), "\n"); len(got) != 80 || got[0] != "20" || got[79] != "99" {
		t.Fatal(got)
	}
	// Escape sequences are left out.
	f.tmux.window("claude-web", "claude", "\x1b[1;32mgreen\x1b[0m \x1b]0;title\x07done\r", 1_000_000, 0, false)
	if _, out = f.api.call(t, "GET", "/copies/web/agents/claude/screen", nil, "", ""); out["screen"] != "green done" {
		t.Fatalf("%q", out["screen"])
	}
}

func (f *stack) prompt(t *testing.T, body map[string]any, who, actAs string) (int, map[string]any) {
	return f.api.call(t, "POST", "/copies/web/agents/claude/prompt", body, who, actAs)
}

func TestStackPromptTypesThroughABufferThenEnter(t *testing.T) {
	f := newStack(t)
	f.tmux.window("claude-web", "claude", "", 1_000_000, 0, false)
	st, out := f.prompt(t, map[string]any{"text": "fix the\ntests\tplease"}, "", "")
	if st != 200 || !reflect.DeepEqual(out, map[string]any{"sent": true, "quiet": false}) {
		t.Fatal(st, out)
	}
	var typed [][]string
	var input string
	for i, c := range f.tmux.calls {
		switch c[0] {
		case "load-buffer":
			input = f.tmux.stdin[i]
			fallthrough
		case "paste-buffer", "send-keys":
			typed = append(typed, c)
		}
	}
	buf := after(typed[0], "-b")
	if !reflect.DeepEqual(typed, [][]string{{"load-buffer", "-b", buf, "-"}, {"paste-buffer", "-d", "-p", "-b", buf, "-t", "=claude-web:=claude"},
		{"send-keys", "-t", "=claude-web:=claude", "Enter"}}) || input != "fix the tests please" {
		t.Fatal(typed, input) // on stdin, newlines as spaces
	}
	for _, c := range f.tmux.calls {
		if strings.Contains(strings.Join(c, " "), "fix the") {
			t.Fatal("never in arguments")
		}
	}
	if f.clock != 100.3 {
		t.Fatal(f.clock) // the paste settles before Enter
	}
}

func near(a, b float64) bool { return a-b < 1e-6 && b-a < 1e-6 }

func TestStackPromptWaitUntilQuiet(t *testing.T) {
	f := newStack(t)
	f.tmux.window("claude-web", "claude", "Claude", 1_000_000, 6, false)
	_, out := f.prompt(t, map[string]any{"text": "hello", "wait": 120, "lines": 7}, "", "")
	if !reflect.DeepEqual(out, map[string]any{"sent": true, "quiet": true, "screen": "> hello" + strings.Repeat("\n.", 6)}) {
		t.Fatal(out)
	}
	// the first look right after Enter, five more changes half a second apart, then three
	// seconds of the same screen
	if !near(f.clock, 100.3+5*0.5+3.0) {
		t.Fatal(f.clock)
	}
}

func TestStackPromptWaitRunsOut(t *testing.T) {
	f := newStack(t)
	f.tmux.window("claude-web", "claude", "Claude", 1_000_000, 0, true)
	_, out := f.prompt(t, map[string]any{"text": "hello", "wait": 10}, "", "")
	if out["quiet"] != false || !near(f.clock, 100.3+10) || !strings.Contains(out["screen"].(string), "> hello") {
		t.Fatal(out, f.clock)
	}
}

func TestStackWindowEndsWhileWaiting(t *testing.T) {
	f := newStack(t)
	f.tmux.window("claude-web", "claude", "Claude", 1_000_000, 0, true)
	f.tmux.before = func(args []string) {
		if args[0] == "capture-pane" && f.clock > 102 {
			f.tmux.sessions = map[string]map[string]*stackWindow{}
		}
	}
	_, out := f.prompt(t, map[string]any{"text": "hello", "wait": 60}, "", "")
	if !reflect.DeepEqual(out, map[string]any{"sent": true, "quiet": false, "screen": ""}) || f.clock >= 104 {
		t.Fatal(out, f.clock)
	}
}

func TestStackPromptActingAsThePerson(t *testing.T) {
	f := newStack(t)
	f.tmux.window("claude-web", "claude", "", 1_000_000, 0, false)
	_, out := f.prompt(t, map[string]any{"text": "the secret is hunter2"}, agentsADMIN, agentsPAT)
	if !reflect.DeepEqual(out, map[string]any{"sent": true, "quiet": false, "acting_as": agentsPAT}) {
		t.Fatal(out)
	}
	c := f.api.calls()
	if c[len(c)-1]["login"] != agentsPAT {
		t.Fatal(c[len(c)-1])
	}
	found := false
	for _, a := range f.api.tb.Audits() {
		if strings.HasPrefix(a, "as="+agentsPAT+" op=agent_prompt name=web by="+agentsADMIN) {
			found = true
		}
	}
	if !found {
		t.Fatal(f.api.tb.Audits())
	}
	if f.lastAudit() != "agents prompt claude session=claude-web chars=21 wait=0 by="+agentsPAT {
		t.Fatal(f.audits)
	}
	if strings.Contains(strings.Join(f.audits, "\n")+strings.Join(f.api.tb.Audits(), "\n"), "hunter2") {
		t.Fatal("the prompt's text in a record")
	}
}

func TestStackPromptRefusals(t *testing.T) {
	f := newStack(t)
	// Not running: nothing typed.
	_, out := f.prompt(t, map[string]any{"text": "hi"}, "", "")
	if errCode(t, out) != "refused" || f.tmux.calls[len(f.tmux.calls)-1][0] != "list-windows" {
		t.Fatal(out, f.tmux.calls)
	}
	// The bad bodies are the API's own (TestAgentPromptRefusals): the helper isn't asked.
	before := len(f.api.calls())
	if _, out := f.prompt(t, map[string]any{"text": "hi", "wait": 601}, "", ""); errCode(t, out) != "bad_request" ||
		len(f.api.calls()) != before {
		t.Fatal(out)
	}
	if _, out := f.api.call(t, "POST", "/copies/web/agents/gemini/prompt", map[string]any{"text": "hi"}, "", ""); errCode(t, out) != "not_found" {
		t.Fatal(out)
	}
}

// A person has at most agentops.AgentWaitsPerLog prompts waiting at once; a slot is given
// back when its prompt answers. The Python fills the count by hand; here each waiting
// prompt sends the next while it waits (on its first look at the screen), so the slots are
// held by real prompts, and the one past the most is refused.
func TestStackWaitingPromptsPerPerson(t *testing.T) {
	f := newStack(t)
	f.tmux.window("claude-web", "claude", "", 1_000_000, 0, false)
	held := 0
	var over map[string]any
	f.tmux.before = func(args []string) {
		if args[0] != "capture-pane" || over != nil {
			return
		}
		held++
		if held < agentops.AgentWaitsPerLog {
			f.prompt(t, map[string]any{"text": "hi", "wait": 5}, "", "")
			return
		}
		_, over = f.prompt(t, map[string]any{"text": "hi", "wait": 5}, "", "")
	}
	_, out := f.prompt(t, map[string]any{"text": "hi", "wait": 5}, "", "")
	if out["sent"] != true {
		t.Fatal(out)
	}
	if over == nil || errCode(t, over) != "refused" || !strings.Contains(errMessage(t, over), "waiting already") {
		t.Fatal(held, over)
	}
	// The slots are given back: a waiting prompt is taken again.
	f.tmux.before = nil
	if _, out := f.prompt(t, map[string]any{"text": "hi", "wait": 5}, "", ""); out["sent"] != true {
		t.Fatal(out)
	}
}

// A prompt's wait doesn't hold up other changes, and the API waits longer than it.
func TestStackHelperLock(t *testing.T) {
	for op, want := range map[string]helper.Mode{"agent_prompt": helper.Unlocked, "agent_screen": helper.ReadOnly,
		"agent_list": helper.ReadOnly} {
		if m, ok := helper.ModeOf(op); !ok || m != want {
			t.Error(op, m)
		}
	}
	timeout, ok := apiv1.HelperTimeouts["agent_prompt"]
	if !ok {
		timeout = 900
	}
	if timeout <= agentops.AgentWaitMax {
		t.Fatal(timeout)
	}
}

// RealTmuxTests: agent_prompt against a real tmux server of its own (-L), a window
// running cat.
func TestRealTmuxPromptAndWait(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux isn't installed")
	}
	f := newStackHelper(t, agentsText)
	f.give("pat", "web")
	sock := "tg-test-" + filepath.Base(f.root)
	if len(sock) > 40 {
		sock = sock[:40]
	}
	tmux := []string{"tmux", "-L", sock, "-f", "/dev/null"}
	run := func(args ...string) error {
		return exec.Command(tmux[0], append(tmux[1:], args...)...).Run()
	}
	if err := run("new-session", "-d", "-s", "claude-web", "-n", "claude", "-x", "80", "-y", "24", "cat"); err != nil {
		t.Skip("tmux can't start here: ", err)
	}
	t.Cleanup(func() { run("kill-server") })
	savedAs := person.AsUser
	t.Cleanup(func() { person.AsUser = savedAs })
	person.AsUser = func(unix string, args []string, o person.Opts) (person.Result, error) {
		cmd := exec.Command(tmux[0], append(tmux[1:], args[1:]...)...)
		if o.Stdin != nil {
			cmd.Stdin = strings.NewReader(*o.Stdin)
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code, err = ee.ExitCode(), nil
		}
		return person.Result{Code: code, Stdout: stdout.String(), Stderr: stderr.String()}, err
	}
	f.h.DryRun = false
	r, err := f.answer(map[string]any{"op": "agent_prompt", "login": agentsPAT, "name": "web", "agent": "claude",
		"text": "hello from the api", "wait": 20, "lines": 5})
	if err != nil || r["quiet"] != true || !strings.Contains(pyjson.String(r["screen"]), "hello from the api") {
		t.Fatal(r, err)
	}
	s, err := f.answer(map[string]any{"op": "agent_screen", "login": agentsPAT, "name": "web", "agent": "claude", "lines": 5})
	if err != nil || !strings.Contains(pyjson.String(s["screen"]), "hello from the api") {
		t.Fatal(s, err)
	}
}
