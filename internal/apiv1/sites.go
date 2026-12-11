package apiv1

// API v1: a copy's site, logs, migrate, reset, checks, errors and Remote Control.
//
// Each handler calls the account helper op the dashboard's own buttons call (copies,
// serve, site_log, migrate, reset, checks, checks_run, errors, rc), as the person the call
// runs as. Remote Control's state comes from rc_status (internal/remotecontrol).

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// SiteActions are the site actions and the serve op's "on" for each.
var SiteActions = map[string]string{"start": "on", "stop": "off", "restart": "restart"}

// LogLines are the log's lines: the default and the most.
var LogLines = [2]int{200, 5000}

// RCFields are the fields of a Remote Control entry the API answers with.
var RCFields = []string{"on", "state", "session_name", "agent", "started_at", "last_activity", "url", "group"}

// siteCopy is one copy's entry from the helper's `copies` op, the way the dashboard lists it.
func siteCopy(c *Ctx, name string) (map[string]any, error) {
	r, err := c.Helper(map[string]any{"op": "copies"})
	if err != nil {
		return nil, err
	}
	cp, ok := asMap(r["copies"])[name]
	if !ok || cp == nil || !pystr.Truthy(asMap(cp)["exists"]) {
		return nil, Err(404, "not_found", "you have no copy called "+name)
	}
	return asMap(cp), nil
}

func siteGet(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	cp, err := siteCopy(c, params["name"])
	if err != nil {
		return 0, nil, err
	}
	out := pyjson.NewOrdered("state", getOr(cp, "serve", "inactive"), "url", getOr(cp, "site", ""),
		"health", getOr(cp, "health", ""), "ports", getOr(cp, "ports", []any{}))
	if v := cp["serve_note"]; pystr.Truthy(v) {
		out.Set("note", v)
	}
	return 200, out, nil
}

func siteSet(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	on, ok := SiteActions[str(getOr(body, "action", ""))]
	if !ok {
		return 0, nil, Err(400, "bad_request", "action must be start, stop or restart")
	}
	r, err := c.Helper(map[string]any{"op": "serve", "name": params["name"], "on": on})
	if err != nil {
		return 0, nil, err
	}
	return 200, pyjson.NewOrdered("url", getOr(r, "site", ""), "action", body["action"]), nil
}

func siteLogs(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	raw := params["lines"]
	lines := LogLines[0]
	if raw != "" {
		n, err := strconv.Atoi(strings.ReplaceAll(pystr.Strip(raw), "_", ""))
		if err != nil {
			n = 0
		}
		lines = n
	}
	if lines < 1 || lines > LogLines[1] {
		return 0, nil, Err(400, "bad_request", fmt.Sprintf("lines must be a whole number from 1 to %d", LogLines[1]))
	}
	r, err := c.Helper(map[string]any{"op": "site_log", "name": params["name"], "lines": lines})
	if err != nil {
		return 0, nil, err
	}
	return 200, pyjson.NewOrdered("log", getOr(r, "log", "")), nil
}

func migrate(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	r, err := c.Helper(map[string]any{"op": "migrate", "name": params["name"]})
	if err != nil {
		return 0, nil, err
	}
	return 200, pyjson.NewOrdered("output", getOr(r, "output", "")), nil
}

func reset(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	if s, ok := body["confirm"].(string); !ok || s != params["name"] {
		return 0, nil, Err(400, "bad_request", "confirm must be the copy's name, "+params["name"])
	}
	r, err := c.Helper(map[string]any{"op": "reset", "name": params["name"]})
	if err != nil {
		return 0, nil, err
	}
	return 200, pyjson.NewOrdered("started", pystr.Truthy(r["started"]), "output", getOr(r, "output", "")), nil
}

func checksGet(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	r, err := c.Helper(map[string]any{"op": "checks", "name": params["name"]})
	if err != nil {
		return 0, nil, err
	}
	return 200, c.Answer(r, "ok"), nil
}

func checksRun(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	payload := map[string]any{"op": "checks_run", "name": params["name"], "action": "run"}
	if v := body["check"]; pystr.Truthy(v) {
		payload["check"] = str(v)
	}
	return c.Job("checks_run", payload, nil)
}

func siteErrors(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	var since bool
	switch strings.ToLower(params["since_start"]) {
	case "1", "true", "yes":
		since = true
	}
	r, err := c.Helper(map[string]any{"op": "errors", "name": params["name"], "since_start": since})
	if err != nil {
		return 0, nil, err
	}
	return 200, c.Answer(r, "ok"), nil
}

func rcEntry(e map[string]any) *pyjson.Ordered {
	out := pyjson.NewOrdered()
	for _, k := range RCFields {
		if v, ok := e[k]; ok {
			out.Set(k, v)
		}
	}
	return out
}

func rcGet(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	r, err := c.Helper(map[string]any{"op": "rc_status", "name": params["name"]})
	if err != nil {
		return 0, nil, err
	}
	e, ok := asMap(r["sessions"])[params["name"]]
	if !ok || e == nil {
		return 0, nil, Err(404, "not_found", "you have no copy or group called "+params["name"])
	}
	return 200, rcEntry(asMap(e)), nil
}

func rcList(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	r, err := c.Helper(map[string]any{"op": "rc_status"})
	if err != nil {
		return 0, nil, err
	}
	sessions := asMap(r["sessions"])
	// In the helper's order (its copies, then its groups, as on the person's list): the
	// answer's objects are *pyjson.Ordered. An answer without that order (a test's fake
	// map): by name.
	var names []string
	if o, ok := r["sessions"].(*pyjson.Ordered); ok {
		names = o.Keys()
	} else {
		names = make([]string, 0, len(sessions))
		for n := range sessions {
			names = append(names, n)
		}
		sort.Strings(names)
	}
	list := []any{}
	for _, n := range names {
		e := asMap(sessions[n])
		if !pystr.Truthy(e["on"]) {
			continue
		}
		o := pyjson.NewOrdered("name", n, "kind", getOr(e, "kind", "copy"))
		rc := rcEntry(e)
		for _, k := range rc.Keys() {
			v, _ := rc.Get(k)
			o.Set(k, v)
		}
		list = append(list, o)
	}
	return 200, pyjson.NewOrdered("sessions", list), nil
}

func rcSet(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	on, ok := body["on"].(bool)
	if !ok {
		return 0, nil, Err(400, "bad_request", "on must be true or false")
	}
	word := "off"
	if on {
		word = "on"
	}
	r, err := c.Helper(map[string]any{"op": "rc", "name": params["name"], "on": word})
	if err != nil {
		return 0, nil, err
	}
	return 200, pyjson.NewOrdered("on", on, "rc", getOr(r, "rc", "")), nil
}

func registerSites() {
	MustAdd(Route{Method: "GET", Path: "/copies/{name}/site", Scope: "read", MCP: "get_site",
		Summary: "A copy's site: state, address, health and ports", Fn: siteGet})
	MustAdd(Route{Method: "POST", Path: "/copies/{name}/site", Scope: "control", MCP: "set_site",
		Summary: "Start, stop or restart a copy's site",
		Body:    []Field{{"action", "string", true, "start, stop or restart"}}, Fn: siteSet})
	MustAdd(Route{Method: "GET", Path: "/copies/{name}/logs", Scope: "read", MCP: "get_logs",
		Summary: "The end of a copy's site log",
		Query:   []Field{{"lines", "integer", false, "how many lines, 1 to 5000 (default 200)"}}, Fn: siteLogs})
	MustAdd(Route{Method: "POST", Path: "/copies/{name}/migrate", Scope: "control", MCP: "migrate",
		Summary: "Run a copy's migrate command", Fn: migrate})
	MustAdd(Route{Method: "POST", Path: "/copies/{name}/reset", Scope: "control", MCP: "reset_data",
		Summary: "Reset a copy's data; confirm must be the copy's name",
		Body:    []Field{{"confirm", "string", true, "the copy's name, to confirm"}}, Fn: reset})
	MustAdd(Route{Method: "GET", Path: "/copies/{name}/checks", Scope: "read", MCP: "get_checks",
		Summary: "A copy's checks and their last results", Fn: checksGet})
	MustAdd(Route{Method: "POST", Path: "/copies/{name}/checks/run", Scope: "control", MCP: "run_checks",
		Summary: "Run a copy's checks (all, or one) as a job",
		Body:    []Field{{"check", "string", false, "one check's name (default: all)"}}, Fn: checksRun})
	MustAdd(Route{Method: "GET", Path: "/copies/{name}/errors", Scope: "read", MCP: "get_errors",
		Summary: "A copy's errors, grouped",
		Query:   []Field{{"since_start", "boolean", false, "only those since the copy last started"}}, Fn: siteErrors})
	MustAdd(Route{Method: "GET", Path: "/copies/{name}/rc", Scope: "read", MCP: "get_remote_control",
		Summary: "A copy's or group's Remote Control: on; state (connected: Claude runs with Remote Control and " +
			"its screen changed in the last 5 minutes; idle: it runs and its screen hasn't changed for " +
			"longer; offline: on, with no such Claude running; off); session_name, the name the Claude app " +
			"shows (the running Claude's; with none running, the name its next start gets: the machine " +
			"prefix, then the repository prefix and the copy's name, or the group prefix); agent; started_at and last_activity (seconds since 1970); url, the session on claude.ai, " +
			"when Claude Code's files show it; group, for a copy in a group (the group's Claude is its Claude)",
		Fn: rcGet})
	MustAdd(Route{Method: "GET", Path: "/remote-control", Scope: "read", MCP: "list_remote_control",
		Summary: "Every Remote Control that is on, across your copies and groups: each one's name, kind " +
			"(copy or group) and the fields of GET /copies/{name}/rc", Fn: rcList})
	MustAdd(Route{Method: "POST", Path: "/copies/{name}/rc", Scope: "control", MCP: "set_remote_control",
		Summary: "Turn a copy's Remote Control on or off",
		Body:    []Field{{"on", "boolean", true, "true to turn it on, false to turn it off"}}, Fn: rcSet})
}
