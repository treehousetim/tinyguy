// The MCP server (tests/test_mcp.py): POST /mcp with JSON-RPC 2.0, the Bearer token, the
// tools made from the API v1 routes that have an MCP name, filtered by the token's scopes,
// and tool calls that run through apiv1.DispatchAs with Act-As.
package mcp_test

import (
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/apiv1"
	"github.com/treehousetim/tinyguy/internal/apiv1/apiv1test"
	"github.com/treehousetim/tinyguy/internal/mcp"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/testenv"
)

// call is one handler call: who it ran as, the admin acting, the tool, its params, its body.
type call struct {
	login, actor, tool string
	params             map[string]string
	body               map[string]any
}

var (
	calls []call
	tb    *apiv1test.Backend
	tok   = map[string]string{}
)

func record(tool string) apiv1.Handler {
	return func(c *apiv1.Ctx, params map[string]string, body map[string]any) (int, any, error) {
		calls = append(calls, call{c.Login, c.Actor, tool, params, body})
		switch tool {
		case "list_branches", "plain":
			return 200, pyjson.NewOrdered("branches", []any{"main", "dev"}, "copy", params["name"]), nil
		case "create_branch":
			if params["name"] == "gone" {
				return 0, nil, apiv1.Err(404, "not_found", "No copy named gone")
			}
			return 200, pyjson.NewOrdered("copy", params["name"], "branch", body["name"], "from", body["from"]), nil
		case "site_logs":
			return 200, map[string]any{"lines": params["lines"], "since_start": params["since_start"]}, nil
		}
		return 200, nil, nil
	}
}

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	mcp.Version = func() string { return "v0.0.0-test" }
	var added []*apiv1.Route
	for _, r := range []apiv1.Route{
		{Method: "GET", Path: "/mcptest/{name}/branches", Scope: "read", Summary: "List a copy's branches", MCP: "t_list_branches",
			Fn: record("list_branches")},
		{Method: "POST", Path: "/mcptest/{name}/branches", Scope: "control", Summary: "Create a branch and switch to it",
			MCP: "t_create_branch", Body: []apiv1.Field{{Name: "name", Type: "string", Required: true, Desc: "The branch's name"},
				{Name: "from", Type: "string", Desc: "Start point"}}, Fn: record("create_branch")},
		{Method: "GET", Path: "/mcptest/{name}/logs", Scope: "read", Summary: "The site's log", MCP: "t_site_logs",
			Query: []apiv1.Field{{Name: "lines", Type: "integer", Desc: "How many lines"}, {Name: "since_start", Type: "boolean"}},
			Fn:    record("site_logs")},
		{Method: "DELETE", Path: "/mcptest/{name}", Scope: "control", Summary: "Remove a copy", MCP: "t_remove_copy",
			Fn: func(*apiv1.Ctx, map[string]string, map[string]any) (int, any, error) {
				return 0, nil, &apiv1.ApiError{Status: 409, Code: "blocked", Message: "The copy has work that isn't pushed",
					Extra: pyjson.NewOrdered("blockers", map[string]any{"dirty": 2})}
			}},
		{Method: "GET", Path: "/mcptest/{name}/files", Scope: "read", Summary: "A copy's files", MCP: "t_files",
			Fn: func(c *apiv1.Ctx, params map[string]string, body map[string]any) (int, any, error) {
				r, err := c.Helper(map[string]any{"op": "copy_files", "name": params["name"]})
				return 200, r, err
			}},
		{Method: "GET", Path: "/mcptest/{name}/plain", Scope: "read", Summary: "Not a tool", Fn: record("plain")},
	} {
		added = append(added, apiv1.MustAdd(r))
	}
	tb = apiv1test.New(func(map[string]any) map[string]any { return map[string]any{"ok": true, "files": []any{}} }).Install()
	tb.AddPerson("pat@example.com", "", "", "")
	tb.AddPerson("bob@example.com", "", "", "")
	tb.AddPerson("ann@example.com", "admin", "", "")
	tb.AddPerson("old@example.com", "", "revoked", "")
	tok["read"] = tb.Token("pat@example.com", []string{"read"}, "read only", "", 0)
	tok["all"] = tb.Token("pat@example.com", nil, "laptop", "", 0)
	tok["admin"] = tb.Token("tim@example.com", nil, "admin laptop", "admin", 0)
	code := m.Run()
	tb.Uninstall()
	for _, r := range added { // the registry is shared with the other tests (OpenAPI)
		apiv1.Remove(r)
	}
	done()
	os.Exit(code)
}

// post sends one request: payload as JSON (or raw), with the token named (a key of tok,
// a token, or "" for none).
func post(t *testing.T, payload any, token string, headers map[string]string, raw []byte) (int, map[string]string, map[string]any) {
	t.Helper()
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		if v, ok := tok[token]; ok {
			token = v
		}
		h.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		h.Set(k, v)
	}
	if raw == nil {
		raw = pyjson.MustDumps(payload, pyjson.Default)
	}
	status, rh, body := mcp.Handle("POST", h, raw)
	if body == nil {
		return status, rh, nil
	}
	var out map[string]any
	if err := json.Unmarshal(pyjson.MustDumps(body, pyjson.Default), &out); err != nil { // what the dashboard sends is JSON
		t.Fatal(err)
	}
	return status, rh, out
}

func callTool(t *testing.T, tool string, args map[string]any, token string) map[string]any {
	t.Helper()
	if token == "" {
		token = "all"
	}
	status, _, out := post(t, map[string]any{"jsonrpc": "2.0", "id": 7, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": args}}, token, nil, nil)
	if status != 200 {
		t.Fatalf("%d %v", status, out)
	}
	return out
}

func text(r map[string]any) string {
	return r["content"].([]any)[0].(map[string]any)["text"].(string)
}

func ping() map[string]any { return map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"} }

// ------------------------------------------------------------------ the transport

func TestNoTokenIs401WithABearerChallenge(t *testing.T) {
	status, h, out := post(t, ping(), "", nil, nil)
	if status != 401 || !strings.HasPrefix(h["WWW-Authenticate"], "Bearer") || out["error"].(map[string]any)["code"] != "unauthorized" {
		t.Fatal(status, h, out)
	}
}

func TestABadTokenIs401InvalidToken(t *testing.T) {
	status, h, _ := post(t, ping(), "tg_nope", nil, nil)
	if status != 401 || !strings.Contains(h["WWW-Authenticate"], `error="invalid_token"`) {
		t.Fatal(status, h)
	}
}

func TestGetAndDeleteAre405(t *testing.T) {
	for _, m := range []string{"GET", "DELETE"} {
		h := http.Header{}
		h.Set("Authorization", "Bearer "+tok["all"])
		status, rh, _ := mcp.Handle(m, h, nil)
		if status != 405 || rh["Allow"] != "POST" {
			t.Fatal(m, status, rh)
		}
	}
}

func TestInitialize(t *testing.T) {
	status, h, out := post(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
			"clientInfo": map[string]any{"name": "test", "version": "1"}}}, "all", nil, nil)
	if status != 200 || h["Mcp-Session-Id"] == "" || out["id"] != 1.0 {
		t.Fatal(status, h, out)
	}
	r := out["result"].(map[string]any)
	if r["protocolVersion"] != "2025-06-18" || !reflect.DeepEqual(r["capabilities"], map[string]any{"tools": map[string]any{}}) ||
		r["serverInfo"].(map[string]any)["name"] != "tinyguy" || r["serverInfo"].(map[string]any)["version"] != "v0.0.0-test" {
		t.Fatal(r)
	}
}

func TestInitializeSaysWhichTinyGuyThisIs(t *testing.T) {
	old := apiv1.Machine
	apiv1.Machine = func() apiv1.MachineInfo {
		return apiv1.MachineInfo{Dashboard: "tinyguy.example.com", Hostname: "tinyguy"}
	}
	defer func() { apiv1.Machine = old }()
	_, _, out := post(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2025-06-18"}}, "all", nil, nil)
	r := out["result"].(map[string]any)
	if r["serverInfo"].(map[string]any)["title"] != "Tiny Guy · tinyguy.example.com" {
		t.Fatal(r["serverInfo"])
	}
	if in, _ := r["instructions"].(string); !strings.HasPrefix(in, "This is the Tiny Guy at tinyguy.example.com (host name tinyguy); the identify tool says so again. ") {
		t.Fatal(in)
	}
}

func TestInitializeAccepts20250326AndAnswersItsOwnForOthers(t *testing.T) {
	for _, c := range []struct {
		asked    any
		answered string
	}{{"2025-03-26", "2025-03-26"}, {"2024-11-05", "2025-06-18"}, {nil, "2025-06-18"}} {
		_, _, out := post(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize",
			"params": map[string]any{"protocolVersion": c.asked}}, "all", nil, nil)
		if got := out["result"].(map[string]any)["protocolVersion"]; got != c.answered {
			t.Errorf("%v: %v", c.asked, got)
		}
	}
}

func TestTheSessionIDIsNeverRequired(t *testing.T) {
	status, _, out := post(t, map[string]any{"jsonrpc": "2.0", "id": "a", "method": "tools/list"}, "all", nil, nil)
	if status != 200 || out["result"].(map[string]any)["tools"] == nil || out["id"] != "a" {
		t.Fatal(status, out)
	}
	if status, _, _ := post(t, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "ping"}, "all",
		map[string]string{"Mcp-Session-Id": "whatever"}, nil); status != 200 {
		t.Fatal(status)
	}
}

func TestNotificationsGet202AndNoBody(t *testing.T) {
	status, _, out := post(t, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}, "all", nil, nil)
	if status != 202 || out != nil {
		t.Fatal(status, out)
	}
}

func TestPing(t *testing.T) {
	h := http.Header{}
	h.Set("Authorization", "Bearer "+tok["all"])
	_, _, body := mcp.Handle("POST", h, []byte(`{"jsonrpc": "2.0", "id": 3, "method": "ping"}`))
	if got := string(pyjson.MustDumps(body, pyjson.Default)); got != `{"jsonrpc": "2.0", "id": 3, "result": {}}` {
		t.Fatal(got)
	}
}

func TestErrors(t *testing.T) {
	status, _, out := post(t, nil, "all", nil, []byte("{nope"))
	if status != 400 || out["error"].(map[string]any)["code"] != float64(mcp.ParseError) {
		t.Fatal(status, out)
	}
	_, _, out = post(t, map[string]any{"jsonrpc": "2.0", "id": 4, "method": "resources/list"}, "all", nil, nil)
	if out["error"].(map[string]any)["code"] != float64(mcp.MethodNotFound) {
		t.Fatal(out)
	}
	_, _, out = post(t, map[string]any{"id": 4, "method": "ping"}, "all", nil, nil)
	if out["error"].(map[string]any)["code"] != float64(mcp.InvalidRequest) || out["id"] != 4.0 {
		t.Fatal(out)
	}
	if status, _, _ := post(t, ping(), "all", map[string]string{"MCP-Protocol-Version": "1999-01-01"}, nil); status != 400 {
		t.Fatal(status)
	}
	if status, _, _ := post(t, ping(), "all", map[string]string{"MCP-Protocol-Version": "2025-03-26"}, nil); status != 200 {
		t.Fatal(status)
	}
	for _, raw := range []string{`{"jsonrpc": "2.0", "id": 1.5, "method": "ping"}`, `{"jsonrpc": "2.0", "id": null, "method": "ping"}`,
		`{"jsonrpc": "2.0", "id": true, "method": "ping"}`, `{"jsonrpc": "2.0", "id": 1, "method": 5}`,
		`{"jsonrpc": "2.0", "id": 1, "method": "ping", "params": [1]}`, `"ping"`} {
		status, _, out := post(t, nil, "all", nil, []byte(raw))
		if status != 200 || out["error"].(map[string]any)["code"] != float64(mcp.InvalidRequest) {
			t.Errorf("%s: %d %v", raw, status, out)
		}
	}
	// a bool id is an int to Python: echoed back
	_, _, out = post(t, nil, "all", nil, []byte(`{"jsonrpc": "2.0", "id": true, "method": "ping"}`))
	if out["id"] != true {
		t.Fatal(out)
	}
	if status, _, out := post(t, nil, "all", nil, []byte(strings.Repeat(" ", mcp.MaxBody+1))); status != 413 {
		t.Fatal(status, out)
	}
}

func TestABatchIsRefused(t *testing.T) {
	status, _, out := post(t, []any{ping()}, "all", nil, nil)
	if status != 400 || out["error"].(map[string]any)["code"] != float64(mcp.InvalidRequest) {
		t.Fatal(status, out)
	}
}

// ------------------------------------------------------------------ tools

func tools(t *testing.T, token string) map[string]map[string]any {
	_, _, out := post(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}, token, nil, nil)
	m := map[string]map[string]any{}
	for _, x := range out["result"].(map[string]any)["tools"].([]any) {
		tl := x.(map[string]any)
		m[tl["name"].(string)] = tl
	}
	return m
}

func names(m map[string]map[string]any) map[string]bool {
	out := map[string]bool{}
	for k := range m {
		out[k] = true
	}
	return out
}

func TestOneToolPerRouteWithAnMCPNameFilteredByScope(t *testing.T) {
	all := names(tools(t, "all"))
	want := map[string]bool{}
	wantRead := map[string]bool{}
	for _, r := range apiv1.Routes() {
		if r.MCP != "" {
			want[r.MCP] = true
			if r.Scope == "read" {
				wantRead[r.MCP] = true
			}
		}
	}
	for _, n := range []string{"t_list_branches", "t_create_branch", "t_site_logs", "t_remove_copy", "t_files", "whoami", "get_job"} {
		if !all[n] {
			t.Errorf("missing %s", n)
		}
	}
	if !reflect.DeepEqual(all, want) {
		t.Fatal(all)
	}
	read := names(tools(t, "read"))
	if !reflect.DeepEqual(read, wantRead) || read["t_create_branch"] || read["t_remove_copy"] || !read["t_files"] {
		t.Fatal(read)
	}
}

func TestInputSchemas(t *testing.T) {
	tl := tools(t, "all")
	lb := tl["t_list_branches"]
	s := lb["inputSchema"].(map[string]any)
	if s["type"] != "object" || !reflect.DeepEqual(s["required"], []any{"name"}) || len(s["properties"].(map[string]any)) != 2 ||
		s["additionalProperties"] != false {
		t.Fatal(s)
	}
	if lb["annotations"].(map[string]any)["readOnlyHint"] != true || lb["annotations"].(map[string]any)["idempotentHint"] != true {
		t.Fatal(lb["annotations"])
	}
	if lb["description"] != "List a copy's branches (GET /api/v1/mcptest/{name}/branches)" {
		t.Fatal(lb["description"])
	}
	// a body field with the path parameter's name is body_<field>
	cb := tl["t_create_branch"]
	s = cb["inputSchema"].(map[string]any)
	props := s["properties"].(map[string]any)
	if len(props) != 4 || props["from"] == nil || props["act_as"] == nil ||
		!reflect.DeepEqual(s["required"], []any{"name", "body_name"}) ||
		!reflect.DeepEqual(props["body_name"], map[string]any{"type": "string", "description": "The branch's name"}) {
		t.Fatal(s)
	}
	if cb["annotations"].(map[string]any)["readOnlyHint"] != false {
		t.Fatal(cb["annotations"])
	}
	s = tl["t_site_logs"]["inputSchema"].(map[string]any)
	props = s["properties"].(map[string]any)
	if props["lines"].(map[string]any)["type"] != "integer" || !reflect.DeepEqual(props["since_start"], map[string]any{"type": "boolean"}) ||
		props["act_as"].(map[string]any)["type"] != "string" {
		t.Fatal(props)
	}
	if _, ok := tl["whoami"]["inputSchema"].(map[string]any)["required"]; ok {
		t.Fatal("whoami has required arguments")
	}
	// the properties keep the order of the path, the query, the body, then act_as
	h := http.Header{}
	h.Set("Authorization", "Bearer "+tok["all"])
	_, _, body := mcp.Handle("POST", h, []byte(`{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}`))
	raw := string(pyjson.MustDumps(body, pyjson.Default))
	i := strings.Index(raw, `"name": "t_create_branch"`)
	seg := raw[i:]
	if a, b, c, d := strings.Index(seg, `"name": {"type"`), strings.Index(seg, `"body_name": {`), strings.Index(seg, `"from": {`),
		strings.Index(seg, `"act_as": {`); !(a < b && b < c && c < d) {
		t.Fatal(seg[:400])
	}
}

func TestACallRunsTheRoute(t *testing.T) {
	calls = nil
	r := callTool(t, "t_list_branches", map[string]any{"name": "shop"}, "")["result"].(map[string]any)
	if _, ok := r["isError"]; ok {
		t.Fatal(r)
	}
	if r["content"].([]any)[0].(map[string]any)["type"] != "text" {
		t.Fatal(r)
	}
	if text(r) != "{\n  \"branches\": [\n    \"main\",\n    \"dev\"\n  ],\n  \"copy\": \"shop\"\n}" {
		t.Fatalf("%q", text(r))
	}
	if !reflect.DeepEqual(calls, []call{{"pat@example.com", "", "list_branches", map[string]string{"name": "shop"}, map[string]any{}}}) {
		t.Fatal(calls)
	}
	var me map[string]any
	json.Unmarshal([]byte(text(callTool(t, "whoami", map[string]any{}, "")["result"].(map[string]any))), &me)
	if me["login"] != "pat@example.com" || me["token"].(map[string]any)["name"] != "laptop" {
		t.Fatal(me)
	}
}

func TestBodyAndQueryArguments(t *testing.T) {
	calls = nil
	out := callTool(t, "t_create_branch", map[string]any{"name": "shop", "body_name": "feature", "from": "main"}, "")
	var got map[string]any
	json.Unmarshal([]byte(text(out["result"].(map[string]any))), &got)
	if !reflect.DeepEqual(got, map[string]any{"copy": "shop", "branch": "feature", "from": "main"}) {
		t.Fatal(got)
	}
	last := calls[len(calls)-1]
	if !reflect.DeepEqual(last.params, map[string]string{"name": "shop"}) || !reflect.DeepEqual(last.body, map[string]any{"name": "feature", "from": "main"}) {
		t.Fatal(last)
	}
	callTool(t, "t_site_logs", map[string]any{"name": "shop", "lines": 50, "since_start": true}, "")
	if p := calls[len(calls)-1].params; !reflect.DeepEqual(p, map[string]string{"name": "shop", "lines": "50", "since_start": "true"}) {
		t.Fatal(p)
	}
}

func TestBadArgumentsAreAToolError(t *testing.T) {
	calls = nil
	for _, args := range []map[string]any{{}, {"name": "shop"}, {"name": "shop", "body_name": 3},
		{"name": "shop", "body_name": "x", "zap": 1}, {"name": "a/b", "body_name": "x"}, {"name": "shop", "body_name": "x", "act_as": ""}} {
		r := callTool(t, "t_create_branch", args, "")["result"].(map[string]any)
		if r["isError"] != true || !strings.HasPrefix(text(r), "bad_request: ") {
			t.Errorf("%v: %v", args, r)
		}
	}
	if len(calls) != 0 {
		t.Fatal(calls)
	}
	// the problems in the order the Python finds them: unknown arguments (in the order sent), then each argument
	h := http.Header{}
	h.Set("Authorization", "Bearer "+tok["all"])
	_, _, body := mcp.Handle("POST", h, []byte(`{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": "t_create_branch",
	  "arguments": {"zz": 1, "aa": 2, "body_name": 3}}}`))
	raw := string(pyjson.MustDumps(body, pyjson.Default))
	want := `bad_request: unknown argument zz; unknown argument aa; name is required and must be a string; body_name must be a string`
	if !strings.Contains(raw, want) {
		t.Fatal(raw)
	}
}

func TestAnUnknownToolOrOneOutOfScopeIsInvalidParams(t *testing.T) {
	out := callTool(t, "nope", map[string]any{}, "")
	if out["error"].(map[string]any)["code"] != float64(mcp.InvalidParams) {
		t.Fatal(out)
	}
	out = callTool(t, "t_create_branch", map[string]any{"name": "shop", "body_name": "x"}, "read")
	e := out["error"].(map[string]any)
	if e["code"] != float64(mcp.InvalidParams) || !strings.Contains(e["message"].(string), "control") {
		t.Fatal(out)
	}
}

func TestAPIErrorsAreToolErrorsWithTheMessage(t *testing.T) {
	r := callTool(t, "t_create_branch", map[string]any{"name": "gone", "body_name": "x"}, "")["result"].(map[string]any)
	if r["isError"] != true || text(r) != "not_found: No copy named gone" {
		t.Fatal(r)
	}
	r = callTool(t, "t_remove_copy", map[string]any{"name": "shop"}, "")["result"].(map[string]any)
	tx := text(r)
	if r["isError"] != true || !strings.HasPrefix(tx, "blocked: The copy has work that isn't pushed\n") {
		t.Fatal(r)
	}
	var rest map[string]any
	json.Unmarshal([]byte(strings.SplitN(tx, "\n", 2)[1]), &rest)
	if !reflect.DeepEqual(rest, map[string]any{"blockers": map[string]any{"dirty": 2.0}}) {
		t.Fatal(rest)
	}
}

// ------------------------------------------------------------------ Act-As

func TestAnAdminActsAsAPersonForOneCall(t *testing.T) {
	calls = nil
	tb.ClearAudits()
	r := callTool(t, "t_list_branches", map[string]any{"name": "shop", "act_as": "pat@example.com"}, "admin")["result"].(map[string]any)
	if _, ok := r["isError"]; ok {
		t.Fatal(r)
	}
	tx := text(r)
	if !strings.HasPrefix(tx, "(acting as pat@example.com)\n") {
		t.Fatal(tx)
	}
	var got map[string]any
	json.Unmarshal([]byte(strings.SplitN(tx, "\n", 2)[1]), &got)
	if got["acting_as"] != "pat@example.com" {
		t.Fatal(got)
	}
	if last := calls[len(calls)-1]; last.login != "pat@example.com" || last.actor != "tim@example.com" {
		t.Fatal(last)
	}
	found := false
	for _, a := range tb.Audits() {
		if strings.Contains(a, "as=pat@example.com") && strings.Contains(a, "by=tim@example.com") {
			found = true
		}
	}
	if !found {
		t.Fatal(tb.Audits())
	}
	callTool(t, "t_list_branches", map[string]any{"name": "shop"}, "admin")
	if last := calls[len(calls)-1]; last.login != "tim@example.com" || last.actor != "" {
		t.Fatal(last)
	}
}

func TestActAsRefusals(t *testing.T) {
	for _, c := range []struct{ token, who string }{{"all", "bob@example.com"}, {"admin", "ann@example.com"},
		{"admin", "old@example.com"}, {"admin", "nobody@example.com"}} {
		r := callTool(t, "t_list_branches", map[string]any{"name": "shop", "act_as": c.who}, c.token)["result"].(map[string]any)
		if r["isError"] != true || !(strings.HasPrefix(text(r), "forbidden: ") || strings.HasPrefix(text(r), "not_found: ")) {
			t.Errorf("%v: %v", c, r)
		}
	}
}

func TestPersonOnlyOperationsStayThePersons(t *testing.T) {
	r := callTool(t, "t_files", map[string]any{"name": "shop", "act_as": "pat@example.com"}, "admin")["result"].(map[string]any)
	if r["isError"] != true || !strings.HasPrefix(text(r), "forbidden: ") {
		t.Fatal(r)
	}
	if r := callTool(t, "t_files", map[string]any{"name": "shop"}, "")["result"].(map[string]any); r["isError"] != nil {
		t.Fatal(r)
	}
}

func TestAnActAsHeaderAppliesToCallsWithoutActAs(t *testing.T) {
	calls = nil
	for _, args := range []map[string]any{{"name": "shop"}, {"name": "shop", "act_as": "bob@example.com"}} {
		_, _, out := post(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": "t_list_branches", "arguments": args}}, "admin", map[string]string{"Act-As": "pat@example.com"}, nil)
		if out["result"].(map[string]any)["isError"] != nil {
			t.Fatal(out)
		}
	}
	if len(calls) != 2 || calls[0].login != "pat@example.com" || calls[0].actor != "tim@example.com" ||
		calls[1].login != "bob@example.com" || calls[1].actor != "tim@example.com" {
		t.Fatal(calls)
	}
	status, _, out := post(t, ping(), "admin", map[string]string{"Act-As": "ann@example.com"}, nil)
	if status != 403 || out["error"].(map[string]any)["code"] != "forbidden" {
		t.Fatal(status, out)
	}
}
