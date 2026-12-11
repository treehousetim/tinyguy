// API v1, the coding agents in a copy's agent terminal (tests/test_api_v1_agents.py): the
// API's side. The Python runs these against the real account helper with a fake tmux;
// the helper's side (tmux, the wait, the audit records, its own checks) is
// internal/helper/agentops's to test. Here a fake helper answers as that helper does, and
// the tests check what the API sends, what it refuses before asking, and what it answers.
package apiv1_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/apiv1"
	"github.com/treehousetim/tinyguy/internal/apiv1/apiv1test"
	"github.com/treehousetim/tinyguy/internal/pyjson"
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
	// The registry's order is the Python's import order: the framework's, copies, sites, agents
	// (the OpenAPI document and tools/list follow it).
	var tools []string
	for _, r := range apiv1.Routes() {
		tools = append(tools, r.MCP)
	}
	want := []string{"whoami", "get_job", "list_copies", "get_copy", "create_copy", "remove_copy", "get_status",
		"list_branches", "create_branch", "checkout", "pull", "get_site", "set_site", "get_logs", "migrate",
		"reset_data", "get_checks", "run_checks", "get_errors", "get_remote_control", "list_remote_control",
		"set_remote_control", "list_agents", "start_stop_agent", "prompt_agent", "read_agent_screen"}
	if !reflect.DeepEqual(tools, want) {
		t.Fatal(tools)
	}
}
