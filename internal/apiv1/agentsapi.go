package apiv1

// API v1: the coding agents in a copy's (or group's) agent terminal.
//
// A copy's agent terminal is the person's tmux session claude-<name>, one window per
// coding agent (claude, codex, grok, agy: the ones turned on on this machine). A group's
// agent terminal answers under the group's name; a group member's name gives its group.
// Every call goes through the account helper, which runs tmux as the person (ops
// agent_list, agent_start, agents_close, agent_screen, agent_prompt in
// internal/helper/agentops).
//
// Sending a prompt types the text into the agent's window and presses Enter, as the
// messaging plugin does (pluginapi.Terminal.type_into). With wait, the call returns when
// the window's screen has stayed the same for the helper's AGENT_QUIET seconds (quiet:
// true) or after wait seconds (quiet: false), with the last lines of the screen. An admin
// acting as the person may prompt, as in View as; Ctx audits the call.

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/treehousetim/tinyguy/internal/agents"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

const (
	WaitMax      = 600
	LinesDefault = 80
	LinesMax     = 2000
	TextMax      = 16000
)

// Escape sequences (CSI, OSC, the two-character ones) and control characters other than
// newline and tab: tmux's capture without -e has none, and the API never passes one on.
var ansiRE = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]|[\x00-\x08\x0b-\x1f\x7f]`)

// StripANSI leaves out escape sequences and control characters but newline and tab.
func StripANSI(text string) string { return ansiRE.ReplaceAllString(text, "") }

func agentParam(params map[string]string) (string, error) {
	agent := params["agent"]
	if _, ok := agents.Agents[agent]; !ok {
		return "", Err(404, "not_found", fmt.Sprintf("%s isn't an agent. The agents: %s.", pystr.Repr(agent),
			strings.Join(agents.Order, ", ")))
	}
	return agent, nil
}

// numberIn is a number from the body (an integer) or the query (digits), low to high;
// def when it isn't given.
func numberIn(value any, field string, low, high, def int64) (int64, error) {
	if value == nil {
		return def, nil
	}
	if s, ok := value.(string); ok {
		if s == "" {
			return def, nil
		}
		t := pystr.Strip(s)
		if t != "" && strings.Trim(t, "0123456789") == "" {
			if n, err := strconv.ParseInt(t, 10, 64); err == nil {
				value = n
			}
		}
	}
	n, ok := intOf(value)
	if !ok || !isInt(value) || n < low || n > high {
		return 0, Err(400, "bad_request", fmt.Sprintf("%s must be a number from %d to %d", field, low, high))
	}
	return n, nil
}

func listAgents(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	r, err := c.Helper(map[string]any{"op": "agent_list", "name": params["name"]})
	if err != nil {
		return 0, nil, err
	}
	out := []any{}
	for _, x := range asList(getOr(r, "agents", []any{})) {
		a := asMap(x)
		out = append(out, pyjson.NewOrdered("agent", key(a, "agent"), "installed", pystr.Truthy(key(a, "installed")),
			"running", pystr.Truthy(key(a, "running")), "quiet_for_seconds", a["quiet_for_seconds"]))
	}
	return 200, out, nil
}

func startStopAgent(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	agent, err := agentParam(params)
	if err != nil {
		return 0, nil, err
	}
	switch action, _ := body["action"].(string); action {
	case "start":
		r, err := c.Helper(map[string]any{"op": "agent_start", "name": params["name"], "agent": agent})
		if err != nil {
			return 0, nil, err
		}
		return 200, pyjson.NewOrdered("agent", agent, "running", true, "started", pystr.Truthy(r["started"])), nil
	case "stop":
		if _, err := c.Helper(map[string]any{"op": "agents_close", "name": params["name"], "agent": agent}); err != nil {
			return 0, nil, err
		}
		return 200, pyjson.NewOrdered("agent", agent, "running", false), nil
	}
	return 0, nil, Err(400, "bad_request", "action must be start or stop")
}

func promptAgent(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	agent, err := agentParam(params)
	if err != nil {
		return 0, nil, err
	}
	text, ok := body["text"].(string)
	if !ok || pystr.Strip(text) == "" || pystr.Len(text) > TextMax {
		return 0, nil, Err(400, "bad_request", fmt.Sprintf("text must be 1 to %d characters", TextMax))
	}
	wait, err := numberIn(body["wait"], "wait", 0, WaitMax, 0)
	if err != nil {
		return 0, nil, err
	}
	lines, err := numberIn(body["lines"], "lines", 1, LinesMax, LinesDefault)
	if err != nil {
		return 0, nil, err
	}
	r, err := c.Helper(map[string]any{"op": "agent_prompt", "name": params["name"], "agent": agent, "text": text,
		"wait": wait, "lines": lines})
	if err != nil {
		return 0, nil, err
	}
	out := pyjson.NewOrdered("sent", true, "quiet", pystr.Truthy(r["quiet"]))
	if wait != 0 {
		s, _ := r["screen"].(string)
		out.Set("screen", StripANSI(s))
	}
	return 200, out, nil
}

func readAgentScreen(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	agent, err := agentParam(params)
	if err != nil {
		return 0, nil, err
	}
	var raw any
	if v, ok := params["lines"]; ok {
		raw = v
	}
	lines, err := numberIn(raw, "lines", 1, LinesMax, LinesDefault)
	if err != nil {
		return 0, nil, err
	}
	r, err := c.Helper(map[string]any{"op": "agent_screen", "name": params["name"], "agent": agent, "lines": lines})
	if err != nil {
		return 0, nil, err
	}
	s, _ := r["screen"].(string)
	return 200, pyjson.NewOrdered("agent", agent, "screen", StripANSI(s), "quiet_for_seconds", r["quiet_for_seconds"]), nil
}

func registerAgents() {
	MustAdd(Route{Method: "GET", Path: "/copies/{name}/agents", Scope: "read", MCP: "list_agents",
		Summary: "The coding agents turned on on this machine, in a copy's or group's agent terminal: " +
			"each one's installed, running, and seconds since its window's screen last changed " +
			"(null when it isn't running).", Fn: listAgents})
	MustAdd(Route{Method: "POST", Path: "/copies/{name}/agents/{agent}", Scope: "agents", MCP: "start_stop_agent",
		Summary: "Start or stop one agent's window in a copy's or group's agent terminal. Starting one that " +
			"runs already changes nothing. Claude's window isn't stopped while Remote Control is on.",
		Body: []Field{{"action", "string", true, "start or stop"}}, Fn: startStopAgent})
	MustAdd(Route{Method: "POST", Path: "/copies/{name}/agents/{agent}/prompt", Scope: "agents", MCP: "prompt_agent",
		Summary: "Type text into an agent's window and press Enter (each newline becomes a space). With wait, " +
			"wait until the window's screen stays the same for 3 seconds (quiet: true) or wait seconds pass " +
			"(quiet: false), then return its last lines.",
		Body: []Field{
			{"text", "string", true, fmt.Sprintf("what to type, 1 to %d characters", TextMax)},
			{"wait", "integer", false, fmt.Sprintf("seconds to wait for the agent to finish, 0 to %d (default 0: "+
				"return right after Enter)", WaitMax)},
			{"lines", "integer", false, fmt.Sprintf("lines of the screen to return, 1 to %d (default %d)", LinesMax, LinesDefault)},
		}, Fn: promptAgent})
	MustAdd(Route{Method: "GET", Path: "/copies/{name}/agents/{agent}/screen", Scope: "read", MCP: "read_agent_screen",
		Summary: "The last lines of an agent's window, as text, and the seconds since its screen last changed. " +
			"Nothing is typed.",
		Query: []Field{{"lines", "integer", false, fmt.Sprintf("lines to return, 1 to %d (default %d)", LinesMax, LinesDefault)}},
		Fn:    readAgentScreen})
}
