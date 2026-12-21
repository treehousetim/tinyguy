// Tiny Guy's MCP server: POST /mcp, the MCP streamable HTTP transport (JSON-RPC 2.0, one
// plain JSON response per request, no SSE stream), standard library only.
//
// Every request carries the same personal API token as the REST API (`Authorization:
// Bearer tg_…`); a request without a valid one gets 401 with `WWW-Authenticate: Bearer`.
// The tools are the API v1 routes registered with an MCP name (internal/apiv1), one tool
// per route, listed only when the token has the route's scope. A tool call runs through
// apiv1.DispatchAs, the code path of the REST API, so auth, scopes, Act-As, audit and
// errors are the same. `act_as` on any tool is the REST API's `Act-As` header for that one
// call; an `Act-As` header on the /mcp request applies to every call in it that has no
// `act_as`.
//
// Methods: initialize, notifications/initialized (and any other notification: 202), ping,
// tools/list, tools/call. One JSON-RPC message per request (no batches). The
// Mcp-Session-Id returned by initialize is never required back: every request stands
// alone.
//
// The dashboard calls Handle(method, headers, body) (dashboard.MCPHandle) and sends what
// it returns: (status, extra headers, a JSON object or nil for no body).

package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/treehousetim/tinyguy/internal/apiv1"
	"github.com/treehousetim/tinyguy/internal/dashboard"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
	"github.com/treehousetim/tinyguy/internal/users"
	"github.com/treehousetim/tinyguy/internal/version"
)

const (
	Protocol   = "2025-06-18"
	ServerName = "tinyguy"
	MaxBody    = 1 << 20
)

// Protocols are the protocol versions this server speaks.
var Protocols = []string{Protocol, "2025-03-26"}

// JSON-RPC error codes
const (
	ParseError     = -32700
	InvalidRequest = -32600
	MethodNotFound = -32601
	InvalidParams  = -32602
	InternalError  = -32603
)

// ActAs is the argument every tool takes to run one call as someone.
const ActAs = "act_as"

func actAsSchema() *pyjson.Ordered {
	return pyjson.NewOrdered("type", "string",
		"description", "An admin's token only: run this one call as this person (their login). "+
			"Refused for another admin, a revoked person or someone without an account.")
}

// PathParams describe the path parameters the routes use.
var PathParams = map[string]string{
	"name":  "The copy's name (for agent tools, a group's name works too)",
	"agent": "The coding agent: claude, codex, grok or agy",
	"id":    "The job's id",
}

var (
	versionOnce sync.Once
	serverVer   string
	// Version is this checkout's version (a variable: tests replace it).
	Version = func() string { return version.Current().Version }
)

func serverVersion() string {
	versionOnce.Do(func() {
		defer func() {
			if recover() != nil { // the version is informational
				serverVer = "unreleased"
			}
		}()
		serverVer = Version()
		if serverVer == "" {
			serverVer = "unreleased"
		}
	})
	return serverVer
}

func init() {
	dashboard.MCPHandle = func(method string, h http.Header, body []byte) (int, map[string]string, any) {
		status, extra, obj := Handle(method, h, body)
		if obj == nil {
			return status, extra, nil
		}
		return status, extra, obj
	}
	dashboard.MCPMaxBody = MaxBody
}

// ------------------------------------------------------------------ HTTP

func rpcError(id any, code int, message string) *pyjson.Ordered {
	return pyjson.NewOrdered("jsonrpc", "2.0", "id", plain(id), "error", pyjson.NewOrdered("code", code, "message", message))
}

func result(id any, r any) *pyjson.Ordered {
	return pyjson.NewOrdered("jsonrpc", "2.0", "id", plain(id), "result", r)
}

func unauthorized(message string, invalid bool) (int, map[string]string, *pyjson.Ordered) {
	challenge := `Bearer realm="tinyguy"`
	if invalid {
		challenge += `, error="invalid_token"`
	}
	return 401, map[string]string{"WWW-Authenticate": challenge},
		pyjson.NewOrdered("error", pyjson.NewOrdered("code", "unauthorized", "message", message))
}

// Handle is one HTTP request to /mcp -> (status, extra response headers, JSON body or nil).
func Handle(method string, h http.Header, body []byte) (int, map[string]string, *pyjson.Ordered) {
	if strings.ToUpper(method) != "POST" {
		// No server-to-client stream (GET) and no session to end (DELETE).
		return 405, map[string]string{"Allow": "POST"},
			pyjson.NewOrdered("error", pyjson.NewOrdered("code", "bad_request", "message", "/mcp takes POST only."))
	}
	if apiv1.Bearer(h) == "" {
		return unauthorized("Send an API token: Authorization: Bearer tg_… "+
			"(make one in Settings → Personal → API tokens).", false)
	}
	ctx, err := apiv1.Authenticate(h, nil, "mcp")
	if err != nil {
		var ae *apiv1.ApiError
		if !errors.As(err, &ae) {
			ae = apiv1.Err(503, "unavailable", err.Error())
		}
		if ae.Status == 401 {
			return unauthorized(ae.Message, true)
		}
		return ae.Status, map[string]string{}, ae.Body()
	}
	if v := apiv1.Header(h, "MCP-Protocol-Version"); v != "" && !inProtocols(v) {
		return 400, map[string]string{}, rpcError(nil, InvalidRequest, fmt.Sprintf("Unsupported MCP-Protocol-Version %s; "+
			"supported: %s", v, strings.Join(Protocols, ", ")))
	}
	if len(body) > MaxBody {
		return 413, map[string]string{}, rpcError(nil, InvalidRequest, "The request is larger than 1 MB.")
	}
	msg, err := decode(body)
	if err != nil {
		return 400, map[string]string{}, rpcError(nil, ParseError, "Parse error: the body isn't JSON.")
	}
	if _, ok := msg.(*list); ok {
		return 400, map[string]string{}, rpcError(nil, InvalidRequest, "Send one JSON-RPC message per request (no batches).")
	}
	extra := map[string]string{}
	reply := message(msg, ctx, extra)
	if reply == nil { // a notification or a response: nothing to say
		return 202, map[string]string{}, nil
	}
	return 200, extra, reply
}

func inProtocols(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	for _, p := range Protocols {
		if p == s {
			return true
		}
	}
	return false
}

// ------------------------------------------------------------------ JSON-RPC

// The message is decoded keeping each object's key order (a tool call's arguments are
// checked in the order they came, as the Python's dict keeps them).
type object struct {
	keys []string
	vals map[string]any
}

type list struct{ items []any }

func (o *object) get(k string) (any, bool) {
	v, ok := o.vals[k]
	return v, ok
}

// plain is a decoded value as the API takes it (map[string]any, []any).
func plain(v any) any {
	switch x := v.(type) {
	case *object:
		m := make(map[string]any, len(x.vals))
		for k, e := range x.vals {
			m[k] = plain(e)
		}
		return m
	case *list:
		out := make([]any, len(x.items))
		for i, e := range x.items {
			out[i] = plain(e)
		}
		return out
	}
	return v
}

// decode is json.loads of the body: one JSON value, objects in key order, numbers as
// json.Number.
func decode(b []byte) (any, error) {
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(b) {
		return nil, errors.New("not UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	v, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("extra data")
	}
	return v, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch d := t.(type) {
	case json.Delim:
		switch d {
		case '{':
			o := &object{vals: map[string]any{}}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k := kt.(string)
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				if _, seen := o.vals[k]; !seen {
					o.keys = append(o.keys, k)
				}
				o.vals[k] = v
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return o, nil
		case '[':
			l := &list{}
			for dec.More() {
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				l.items = append(l.items, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return l, nil
		}
		return nil, errors.New("unexpected delimiter")
	}
	return t, nil
}

// isIntID is isinstance(x, int) for an id (a bool is an int in Python).
func isIntID(v any) bool {
	switch x := v.(type) {
	case bool:
		return true
	case json.Number:
		return !strings.ContainsAny(x.String(), ".eE")
	}
	return false
}

func message(m any, ctx *apiv1.Ctx, session map[string]string) (reply *pyjson.Ordered) {
	msg, ok := m.(*object)
	if !ok {
		return rpcError(nil, InvalidRequest, "Not a JSON-RPC 2.0 message")
	}
	if v, _ := msg.get("jsonrpc"); v != "2.0" {
		id, _ := msg.get("id")
		return rpcError(id, InvalidRequest, "Not a JSON-RPC 2.0 message")
	}
	methodV, hasMethod := msg.get("method")
	if !hasMethod { // a response to a server request: none are sent
		return nil
	}
	paramsV, _ := msg.get("params")
	if !pystr.Truthy(plainTruthy(paramsV)) {
		paramsV = &object{vals: map[string]any{}}
	}
	idV, hasID := msg.get("id")
	notification := !hasID
	method, methodOK := methodV.(string)
	params, paramsOK := paramsV.(*object)
	_, idStr := idV.(string)
	_, idBool := idV.(bool)
	if !methodOK || !paramsOK || (!notification && !idStr && !isIntID(idV)) || idBool {
		if notification {
			return nil
		}
		var id any
		if idStr || isIntID(idV) {
			id = idV
		}
		return rpcError(id, InvalidRequest, "Invalid request")
	}
	if notification { // notifications/initialized, cancelled, …
		return nil
	}
	defer func() {
		if p := recover(); p != nil { // a JSON-RPC error, never a 500
			reply = rpcError(idV, InternalError, "Internal error: "+typeName(p))
		}
	}()
	switch method {
	case "initialize":
		return result(idV, initialize(params, session))
	case "ping":
		return result(idV, pyjson.NewOrdered())
	case "tools/list":
		tools := []any{}
		for _, r := range routes() {
			if ctx.HasScope(r.Scope) {
				tools = append(tools, tool(r))
			}
		}
		return result(idV, pyjson.NewOrdered("tools", tools))
	case "tools/call":
		return toolsCall(idV, params, ctx)
	}
	return rpcError(idV, MethodNotFound, "Method not found: "+method)
}

// plainTruthy makes an ordered value something pystr.Truthy reads.
func plainTruthy(v any) any {
	switch x := v.(type) {
	case *object:
		if len(x.keys) == 0 {
			return map[string]any{}
		}
		return map[string]any{"": nil}
	case *list:
		if len(x.items) == 0 {
			return []any{}
		}
		return []any{nil}
	}
	return v
}

func typeName(v any) string {
	if t, ok := v.(interface{ TypeName() string }); ok {
		return t.TypeName()
	}
	s := fmt.Sprintf("%T", v)
	if i := strings.LastIndex(s, "."); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimPrefix(s, "*")
}

// serverTitle is "Tiny Guy" and the dashboard's address, so two Tiny Guys differ.
func serverTitle(m apiv1.MachineInfo) string {
	if m.Dashboard == "" {
		return "Tiny Guy"
	}
	return "Tiny Guy · " + m.Dashboard
}

// introduction says which Tiny Guy this is, for the agent that has several.
func introduction(m apiv1.MachineInfo) string {
	if m.Dashboard == "" {
		return ""
	}
	s := "This is the Tiny Guy at " + m.Dashboard
	if m.Hostname != "" {
		s += " (host name " + m.Hostname + ")"
	}
	return s + "; the identify tool says so again. "
}

func initialize(params *object, session map[string]string) *pyjson.Ordered {
	m := apiv1.Machine()
	asked, _ := params.get("protocolVersion")
	session["Mcp-Session-Id"] = users.TokenURLSafe(24)
	pv := Protocol
	if inProtocols(asked) {
		pv = asked.(string)
	}
	return pyjson.NewOrdered(
		"protocolVersion", pv,
		"capabilities", pyjson.NewOrdered("tools", pyjson.NewOrdered()),
		"serverInfo", pyjson.NewOrdered("name", ServerName, "title", serverTitle(m), "version", serverVersion()),
		"instructions", introduction(m)+"Tiny Guy's API: your copies of repositories, their branches, sites, checks, errors "+
			"and coding agents. Each tool is one API v1 endpoint. A tool that starts a long job "+
			"returns {\"job\": id}; get_job reports how it is going.",
	)
}

// ------------------------------------------------------------------ tools

// arg is a tool argument that carries a query or body field.
type arg struct {
	name  string
	field apiv1.Field
}

// argNames is the route's path parameters, and its query and body fields keyed by the
// tool argument that carries each one. A query or body field with a path parameter's name
// (POST /copies/{name}/branches {name}) is the argument `<query|body>_<field>`.
func argNames(r *apiv1.Route) (path []string, query, body []arg) {
	path = append(path, r.Params...)
	taken := map[string]bool{ActAs: true}
	for _, p := range path {
		taken[p] = true
	}
	for _, kind := range []string{"query", "body"} {
		fields := r.Query
		if kind == "body" {
			fields = r.Body
		}
		for _, f := range fields {
			a := f.Name
			if taken[a] {
				a = kind + "_" + f.Name
			}
			taken[a] = true
			if kind == "query" {
				query = append(query, arg{a, f})
			} else {
				body = append(body, arg{a, f})
			}
		}
	}
	return path, query, body
}

var schemaTypes = map[string]string{"string": "string", "integer": "integer", "boolean": "boolean", "array": "array", "object": "object"}

func schema(f apiv1.Field) *pyjson.Ordered {
	t, ok := schemaTypes[f.Type]
	if !ok {
		t = "string"
	}
	s := pyjson.NewOrdered("type", t)
	if f.Desc != "" {
		s.Set("description", f.Desc)
	}
	return s
}

func tool(r *apiv1.Route) *pyjson.Ordered {
	path, query, body := argNames(r)
	props := pyjson.NewOrdered()
	required := []string{}
	for _, p := range path {
		s := pyjson.NewOrdered("type", "string")
		if d, ok := PathParams[p]; ok {
			s.Set("description", d)
		}
		props.Set(p, s)
		required = append(required, p)
	}
	for _, args := range [][]arg{query, body} {
		for _, a := range args {
			props.Set(a.name, schema(a.field))
			if a.field.Required {
				required = append(required, a.name)
			}
		}
	}
	props.Set(ActAs, actAsSchema())
	s := pyjson.NewOrdered("type", "object", "properties", props, "additionalProperties", false)
	if len(required) > 0 {
		s.Set("required", required)
	}
	ann := pyjson.NewOrdered("readOnlyHint", r.Method == "GET", "openWorldHint", false)
	if r.Method == "GET" || r.Method == "PUT" || r.Method == "DELETE" {
		ann.Set("idempotentHint", true)
	}
	return pyjson.NewOrdered("name", r.MCP,
		"description", strings.TrimSpace(fmt.Sprintf("%s (%s /api/v1%s)", r.Summary, r.Method, r.Path)),
		"inputSchema", s, "annotations", ann)
}

func routes() []*apiv1.Route {
	var out []*apiv1.Route
	for _, r := range apiv1.Routes() {
		if r.MCP != "" {
			out = append(out, r)
		}
	}
	return out
}

func textResult(text string, isError bool) *pyjson.Ordered {
	r := pyjson.NewOrdered("content", []any{pyjson.NewOrdered("type", "text", "text", text)})
	if isError {
		r.Set("isError", true)
	}
	return r
}

func checkType(a string, v any, f apiv1.Field) string {
	ok := true
	switch f.Type {
	case "string":
		_, ok = v.(string)
	case "integer":
		n, isNum := v.(json.Number)
		ok = isNum && !strings.ContainsAny(n.String(), ".eE")
	case "boolean":
		_, ok = v.(bool)
	case "array":
		_, ok = v.(*list)
	case "object":
		_, ok = v.(*object)
	}
	if ok {
		return ""
	}
	art := "a"
	if f.Type != "" && strings.ContainsRune("aeio", rune(f.Type[0])) {
		art = "an"
	}
	return fmt.Sprintf("%s must be %s %s", a, art, f.Type)
}

func toolsCall(id any, params *object, ctx *apiv1.Ctx) *pyjson.Ordered {
	nameV, _ := params.get("name")
	argsV, _ := params.get("arguments")
	if !pystr.Truthy(plainTruthy(argsV)) {
		argsV = &object{vals: map[string]any{}}
	}
	name, nameOK := nameV.(string)
	args, argsOK := argsV.(*object)
	if !nameOK || !argsOK {
		return rpcError(id, InvalidParams, "tools/call needs a tool name and an arguments object")
	}
	match := apiv1.FindTool(name)
	if match == nil || !ctx.HasScope(match.Scope) {
		why := ""
		if match != nil {
			why = fmt.Sprintf(" (the token doesn't have the %s scope)", match.Scope)
		}
		return rpcError(id, InvalidParams, "Unknown tool: "+name+why)
	}

	path, query, body := argNames(match)
	known := map[string]bool{ActAs: true}
	for _, p := range path {
		known[p] = true
	}
	for _, a := range append(append([]arg{}, query...), body...) {
		known[a.name] = true
	}
	var problems []string
	for _, a := range args.keys {
		if !known[a] {
			problems = append(problems, "unknown argument "+a)
		}
	}
	values, data := map[string]any{}, map[string]any{}
	for _, p := range path {
		v, _ := args.get(p)
		if s, ok := v.(string); !ok || s == "" {
			problems = append(problems, p+" is required and must be a string")
		} else {
			values[p] = s
		}
	}
	for i, list := range [][]arg{query, body} {
		out := values
		if i == 1 {
			out = data
		}
		for _, a := range list {
			v, ok := args.get(a.name)
			if !ok || v == nil {
				if a.field.Required {
					problems = append(problems, a.name+" is required")
				}
				continue
			}
			if bad := checkType(a.name, v, a.field); bad != "" {
				problems = append(problems, bad)
				continue
			}
			out[a.field.Name] = plain(v)
		}
	}
	actAs := ""
	if v, ok := args.get(ActAs); ok && v != nil {
		s, isStr := v.(string)
		if !isStr || s == "" {
			problems = append(problems, ActAs+" must be a person's login")
		}
		actAs = s
	}
	if len(problems) > 0 {
		return result(id, textResult("bad_request: "+strings.Join(problems, "; "), true))
	}
	status, payload := apiv1.DispatchAs(ctx, match, values, data, actAs, "mcp")
	return result(id, render(status, payload))
}

func render(status int, payload *pyjson.Ordered) *pyjson.Ordered {
	if payload == nil {
		payload = pyjson.NewOrdered()
	}
	prefix := ""
	if a, ok := payload.Get("acting_as"); ok && pystr.Truthy(a) {
		prefix = fmt.Sprintf("(acting as %s)\n", pystr.Str(a))
	}
	if status >= 400 {
		var code, msg string
		if e, ok := payload.Get("error"); ok {
			if eo, ok := e.(*pyjson.Ordered); ok {
				if v, ok := eo.Get("code"); ok && pystr.Truthy(v) {
					code = pystr.Str(v)
				}
				if v, ok := eo.Get("message"); ok && pystr.Truthy(v) {
					msg = pystr.Str(v)
				}
			}
		}
		if code == "" {
			code = "error"
		}
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", status)
		}
		text := code + ": " + msg
		rest := pyjson.NewOrdered()
		for _, k := range payload.Keys() {
			if k != "error" && k != "acting_as" {
				v, _ := payload.Get(k)
				rest.Set(k, v)
			}
		}
		if rest.Len() > 0 {
			text += "\n" + string(pyjson.MustDumps(rest, pyjson.Options{Indent: 2}))
		}
		return textResult(prefix+text, true)
	}
	return textResult(prefix+string(pyjson.MustDumps(payload, pyjson.Options{Indent: 2})), false)
}
