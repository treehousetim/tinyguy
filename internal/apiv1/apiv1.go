// Tiny Guy's API, version 1: https://<dashboard>/api/v1/... and the MCP tools
// (internal/mcp), which run the same code.
//
// Who is calling: the edge (Caddy) lets a request to /api/v1 or /mcp through only from a
// tailnet device (the dashboard's /auth), with no identity of its own; the personal API
// token in `Authorization: Bearer tg_…` decides who the caller is. The account helper
// checks the token against its file (internal/apitokens, op api_token_check) on every
// call, so a revoked token, an expired one, or a person taken off the user list stops
// working at once.
//
// Acting as someone: any call may send `Act-As: <login>` (an MCP tool call: the argument
// act_as). That one call then runs as that person. Only an admin's token may; acting as
// another admin, a revoked person or someone without an account is refused. The helper
// records each such call in its audit log and in the person's "acted as you" list; the
// answer carries "acting_as". The person's own things stay theirs: their SSH keys, their
// API tokens, the removal drill-down (copy_check, copy_files, copy_diff), sending a
// copy's work to GitHub and setting secret values (PersonOnlyOps).
//
// A file adds its endpoints with MustAdd (in this package's init, in the Python's import
// order: the framework's, copies, sites, agents):
//
//	MustAdd(Route{Method: "GET", Path: "/copies/{name}/branches", Scope: "read", Summary: "…",
//		MCP: "list_branches", Fn: branches})
//	func branches(c *Ctx, params map[string]string, body map[string]any) (int, any, error)
//
// Body and Query are the fields, in order: {Name, Type ("string"|"integer"|"boolean"|
// "array"|"object"), Required, Desc}. Required fields and their types are checked before
// the handler runs (bad_request). Body nil is the Python's body=None: any fields pass.
//
// A handler returns (status, answer, nil); a list is answered as {"items": [...]}. It
// returns an *ApiError to refuse; Extra keys go beside "error".
//
// Ctx: Login, Unix, Role (who the call runs as: the person acted as, when there is one),
// Actor (the admin's login when acting as someone, else ""), TokenName, Scopes;
// c.Helper(payload) (the person's login, actor and role added; a refusal is
// ApiError(400, "refused", <the helper's text>)); c.Job(kind, payload, follow) → 202.
//
// Errors: {"error": {"code": …, "message": …}}; codes bad_request, unauthorized,
// forbidden, not_found, conflict, refused, unavailable (and internal, for a bug).
//
// Dispatch(method, path, headers, body) is the dashboard's way in (dashboard.APIDispatch);
// the MCP server authenticates once (Authenticate(headers)) and runs each tool with
// DispatchAs(ctx, route, args, …).
//
// Tests: apiv1test.Backend stands in for the account helper (people, tokens, and a
// fake for the other operations).

package apiv1

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/treehousetim/tinyguy/internal/apitokens"
	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/dashboard"
	"github.com/treehousetim/tinyguy/internal/helperclient"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/pystr"
)

// Prefix is the API's place: /api/v1.
var Prefix = [2]string{"api", "v1"}

// MaxBody is the largest request body.
const MaxBody = 64 * 1024

// Types are the field types a route's Body and Query may name.
var Types = []string{"string", "integer", "boolean", "array", "object"}

// Status is each error code's HTTP status.
var Status = map[string]int{"bad_request": 400, "unauthorized": 401, "forbidden": 403, "not_found": 404,
	"conflict": 409, "refused": 400, "unavailable": 503, "internal": 500}

// PersonOnlyOps are the person's own, never done while an admin acts as them (the
// browser's View as refuses the same ones).
var PersonOnlyOps = map[string]bool{"ssh_keys": true, "ssh_key_add": true, "ssh_key_remove": true,
	"copy_check": true, "copy_files": true, "copy_diff": true, "git_send": true, "git_push": true,
	"git_combine": true, "git_resolve": true,
	"changes_read": true, "changes_do": true, "secrets_set": true, "secrets_remove": true,
	"secrets_share": true, "api_tokens": true, "api_token_create": true, "api_token_revoke": true,
	"github_add": true, "github_remove": true, "github_share": true}

// HelperTimeouts are the helper's answer times for the operations that take longer than
// the default 900 seconds (seconds).
var HelperTimeouts = map[string]int{"reset": 2*3600 + 60, "clone": 2*3600 + 60}

// ApiError is a refusal: its HTTP status, code, message, and keys to send beside "error".
type ApiError struct {
	Status  int
	Code    string
	Message string
	Extra   *pyjson.Ordered
}

func (e *ApiError) Error() string { return e.Message }

// Body is {**extra, "error": {"code": …, "message": …}}.
func (e *ApiError) Body() *pyjson.Ordered {
	o := pyjson.NewOrdered()
	if e.Extra != nil {
		for _, k := range e.Extra.Keys() {
			v, _ := e.Extra.Get(k)
			o.Set(k, v)
		}
	}
	o.Set("error", pyjson.NewOrdered("code", e.Code, "message", e.Message))
	return o
}

// Err is ApiError(status, code, message).
func Err(status int, code, message string) *ApiError {
	return &ApiError{Status: status, Code: code, Message: message}
}

// ------------------------------------------------------------------ the account helper

// Helper asks the account helper (provision.request, with the operation's timeout); tests
// replace it (apiv1test.TestBackend). An answer that is JSON but not an object is (nil,
// nil): CallHelper says it "isn't JSON". The answer's objects inside it are
// *pyjson.Ordered, in the helper's key order; its own keys' order is kept beside it (see
// answerKeys) for the answers the API passes on whole.
var Helper = func(payload map[string]any) (map[string]any, error) {
	op, _ := payload["op"].(string)
	t, ok := HelperTimeouts[op]
	if !ok {
		t = 900
	}
	o, err := helperclient.RequestOrdered(payload, "", time.Duration(t)*time.Second)
	if errors.Is(err, helperclient.ErrNotObject) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	m := make(map[string]any, o.Len())
	for _, k := range o.Keys() {
		m[k], _ = o.Get(k)
	}
	answerKeys.Store(mapID(m), orderEntry{m, o.Keys()})
	return m, nil
}

// orderEntry is an answer's keys in the helper's order; m keeps the map alive while its
// address names it, so no other map can take that address meanwhile.
type orderEntry struct {
	m    map[string]any
	keys []string
}

// answerKeys holds each real answer's key order from Helper's return until callHelper
// takes it (a Go map keeps no order; a Python dict does, and the API's JSON shows it).
var answerKeys sync.Map

func mapID(m map[string]any) unsafe.Pointer { return reflect.ValueOf(m).UnsafePointer() }

// Audit writes a record of a call made while acting as someone; tests replace it.
var Audit = func(text string) {
	slog.Info("api " + text)
	audit.Line(text)
}

// CallHelper is the helper's answer; an *ApiError when it doesn't answer or refuses.
func CallHelper(payload map[string]any) (map[string]any, error) {
	r, _, err := callHelper(payload)
	return r, err
}

// callHelper is CallHelper with the answer's keys in the helper's order (nil for an
// answer from a test's fake).
func callHelper(payload map[string]any) (map[string]any, []string, error) {
	r, err := Helper(payload)
	var keys []string
	if r != nil {
		if e, ok := answerKeys.LoadAndDelete(mapID(r)); ok {
			keys = e.(orderEntry).keys
		}
	}
	if err != nil {
		if errors.Is(err, helperclient.ErrNoHelper) {
			return nil, nil, Err(503, "unavailable", "The account helper isn't running here (tinyguy-provision).")
		}
		var ae *ApiError
		if errors.As(err, &ae) {
			return nil, nil, ae
		}
		// provision.request's OSError (a timeout: "timed out") or ValueError (a bad
		// answer: the JSONDecodeError's text), as helperclient words them.
		return nil, nil, Err(503, "unavailable", "The account helper didn't answer: "+err.Error())
	}
	if r == nil {
		return nil, nil, Err(503, "unavailable", "The account helper gave an answer that isn't JSON.")
	}
	if !pystr.Truthy(getOr(r, "ok", true)) {
		code, _ := r["code"].(string)
		if _, ok := Status[code]; !ok {
			code = "refused"
		}
		msg := "refused"
		if e := r["error"]; pystr.Truthy(e) {
			msg = str(e)
		}
		return nil, nil, Err(Status[code], code, msg)
	}
	return r, keys, nil
}

// ------------------------------------------------------------------ routes

// Field is one body or query field: (type, required, description).
type Field struct {
	Name     string
	Type     string
	Required bool
	Desc     string
}

// Handler runs a route: (status, answer, nil) or an error (an *ApiError to refuse).
type Handler func(c *Ctx, params map[string]string, body map[string]any) (int, any, error)

// Route is one endpoint.
type Route struct {
	Method  string
	Path    string
	Scope   string
	Summary string
	Fn      Handler
	MCP     string  // the MCP tool's name ("" for none)
	Body    []Field // nil: the Python's body=None (any fields pass)
	Query   []Field
	Params  []string // the path's {names}, in order
	Regex   *regexp.Regexp
}

// ROUTES is the registry, in the order the routes were added (internal/openapi and
// internal/mcp read it).
var ROUTES []*Route

var segmentRE = regexp.MustCompile(`^(\{[a-z_][a-z0-9_]*\}|[a-z0-9._-]+)$`)

func isType(t string) bool {
	for _, x := range Types {
		if x == t {
			return true
		}
	}
	return false
}

// Add checks a route and adds it to ROUTES (the Python's @route).
func Add(r Route) (*Route, error) {
	r.Method = strings.ToUpper(r.Method)
	switch r.Method {
	case "GET", "POST", "PUT", "PATCH", "DELETE":
	default:
		return nil, fmt.Errorf("%s %s: unknown method", r.Method, r.Path)
	}
	known := false
	for _, s := range apitokens.Scopes {
		if s == r.Scope {
			known = true
		}
	}
	if !known {
		return nil, fmt.Errorf("%s %s: unknown scope %s", r.Method, r.Path, pystr.Repr(r.Scope))
	}
	parts := strings.Split(strings.Trim(r.Path, "/"), "/")
	ok := strings.HasPrefix(r.Path, "/")
	for _, p := range parts {
		if !segmentRE.MatchString(p) {
			ok = false
		}
	}
	if !ok {
		return nil, fmt.Errorf("%s %s: a path is /literal/{name}/…", r.Method, r.Path)
	}
	r.Params = nil
	pat := []string{}
	for _, p := range parts {
		if strings.HasPrefix(p, "{") {
			r.Params = append(r.Params, p[1:len(p)-1])
			pat = append(pat, "([^/]+)")
		} else {
			pat = append(pat, regexp.QuoteMeta(p))
		}
	}
	for _, schema := range [][]Field{r.Body, r.Query} {
		seen := map[string]bool{}
		for _, f := range schema {
			if !isType(f.Type) || f.Name == "" || seen[f.Name] {
				return nil, fmt.Errorf("%s %s: %s: a field is (type, required, description)", r.Method, r.Path, f.Name)
			}
			seen[f.Name] = true
		}
	}
	r.Regex = regexp.MustCompile("^/" + strings.Join(pat, "/") + "$")
	for _, x := range ROUTES {
		if x.Method == r.Method && x.Regex.String() == r.Regex.String() {
			return nil, fmt.Errorf("%s %s is registered twice", r.Method, r.Path)
		}
		if r.MCP != "" && x.MCP == r.MCP {
			return nil, fmt.Errorf("MCP tool %s is registered twice", r.MCP)
		}
	}
	added := r
	ROUTES = append(ROUTES, &added)
	return &added, nil
}

// MustAdd is Add for the routes this package registers (a mistake stops the program, as
// the Python's import would).
func MustAdd(r Route) *Route {
	out, err := Add(r)
	if err != nil {
		panic(err)
	}
	return out
}

// Remove takes a route out of the registry (tests).
func Remove(r *Route) {
	for i, x := range ROUTES {
		if x == r {
			ROUTES = append(ROUTES[:i:i], ROUTES[i+1:]...)
			return
		}
	}
}

// Routes is a copy of the registry.
func Routes() []*Route { return append([]*Route(nil), ROUTES...) }

// FindTool is the route whose MCP tool is name, or nil.
func FindTool(name string) *Route {
	for _, r := range ROUTES {
		if r.MCP != "" && r.MCP == name {
			return r
		}
	}
	return nil
}

// Match is (route, path values) for a path under /api/v1; ApiError 404 / 405.
func Match(method, rel string) (*Route, map[string]string, error) {
	type hit struct {
		r *Route
		m []string
	}
	var found []hit
	allowed := map[string]bool{}
	for _, r := range ROUTES {
		m := r.Regex.FindStringSubmatch(rel)
		if m == nil {
			continue
		}
		if r.Method == method {
			found = append(found, hit{r, m})
		} else {
			allowed[r.Method] = true
		}
	}
	if len(found) == 0 {
		if len(allowed) > 0 {
			ms := make([]string, 0, len(allowed))
			for m := range allowed {
				ms = append(ms, m)
			}
			sort.Strings(ms)
			return nil, nil, Err(405, "bad_request", fmt.Sprintf("%s doesn't take %s; it takes %s.", rel, method,
				strings.Join(ms, ", ")))
		}
		return nil, nil, Err(404, "not_found", fmt.Sprintf("There is no %s %s in the API.", method, rel))
	}
	best := found[0] // /jobs/active before /jobs/{id}
	for _, h := range found[1:] {
		if len(h.r.Params) < len(best.r.Params) {
			best = h
		}
	}
	values := map[string]string{}
	for i, name := range best.r.Params {
		v := unquote(best.m[i+1])
		bad := v == "" || strings.Contains(v, "/") || v == "." || v == ".."
		for _, c := range v {
			if c < 32 {
				bad = true
			}
		}
		if bad {
			return nil, nil, Err(404, "not_found", fmt.Sprintf("There is no %s %s in the API.", method, rel))
		}
		values[name] = v
	}
	return best.r, values, nil
}

// ------------------------------------------------------------------ the caller

// Owner is the token's person.
type Owner struct {
	Login, Unix, Role string
}

// Ctx is who a call runs as.
type Ctx struct {
	Login     string
	Unix      string
	Role      string
	Actor     string // the admin's login while acting as someone
	TokenName string
	TokenID   string
	Scopes    []string
	Expires   int64
	Owner     Owner // the token's person
	token     string

	// orders are the helper's key order of the last answers c.Helper gave, for Answer
	// (a handler passes an answer on right after asking). Only the last few: the MCP
	// server keeps one Ctx for a whole session. Guarded by ordersMu.
	orders []orderEntry
}

var ordersMu sync.Mutex

// keepOrders is how many answers' key order a Ctx remembers.
const keepOrders = 16

// Answer is a helper's answer that c.Helper gave, as JSON in the helper's key order
// (Python passes the dict on as it came), without the drop keys. Keys the handler added,
// and every key of an answer whose order isn't known (a test's fake), come after, sorted.
func (c *Ctx) Answer(r map[string]any, drop ...string) *pyjson.Ordered {
	var keys []string
	if r != nil {
		id := mapID(r)
		ordersMu.Lock()
		for _, e := range c.orders {
			if mapID(e.m) == id {
				keys = e.keys
			}
		}
		ordersMu.Unlock()
	}
	dropped := func(k string) bool {
		for _, d := range drop {
			if k == d {
				return true
			}
		}
		return false
	}
	out := pyjson.NewOrdered()
	for _, k := range keys {
		if v, ok := r[k]; ok && !dropped(k) {
			out.Set(k, v)
		}
	}
	rest := sortedOrdered(without(r, drop...))
	for _, k := range rest.Keys() {
		if _, ok := out.Get(k); !ok {
			v, _ := rest.Get(k)
			out.Set(k, v)
		}
	}
	return out
}

// Acting is whether an admin acts as this person.
func (c *Ctx) Acting() bool { return c.Actor != "" }

// HasScope is whether the token has this scope.
func (c *Ctx) HasScope(s string) bool {
	for _, x := range c.Scopes {
		if x == s {
			return true
		}
	}
	return false
}

// Helper is the helper, as this person (their login, actor and role, as the dashboard
// sends them); while acting as someone, on the record and never for PersonOnlyOps.
func (c *Ctx) Helper(payload map[string]any) (map[string]any, error) {
	op := ""
	if v, ok := payload["op"]; ok {
		op = str(v)
	}
	if c.Actor != "" && PersonOnlyOps[op] {
		return nil, Err(403, "forbidden", fmt.Sprintf("Only %s can do this, not an admin acting as them.", c.Login))
	}
	if c.Actor != "" {
		name := ""
		if v, ok := payload["name"]; ok {
			name = str(v)
		}
		Audit(fmt.Sprintf("as=%s op=%s name=%s by=%s via token %s", c.Login, op, name, c.Actor, c.TokenName))
	}
	p := make(map[string]any, len(payload)+3)
	for k, v := range payload {
		p[k] = v
	}
	p["login"], p["actor"], p["role"] = c.Login, c.Login, c.Role
	r, keys, err := callHelper(p)
	if keys != nil {
		ordersMu.Lock()
		c.orders = append(c.orders, orderEntry{r, keys})
		if len(c.orders) > keepOrders {
			c.orders = append([]orderEntry(nil), c.orders[len(c.orders)-keepOrders:]...)
		}
		ordersMu.Unlock()
	}
	return r, err
}

func header(h http.Header, name string) string {
	if h == nil {
		return ""
	}
	return pystr.Strip(h.Get(name))
}

// Header is a request header's value, trimmed ("" when it isn't there).
func Header(h http.Header, name string) string { return header(h, name) }

// Bearer is the token in `Authorization: Bearer <token>`, or "".
func Bearer(h http.Header) string {
	scheme, tok, _ := strings.Cut(header(h, "Authorization"), " ")
	if strings.ToLower(scheme) == "bearer" {
		return pystr.Strip(tok)
	}
	return ""
}

func check(token, actAs, what string) (*Ctx, error) {
	r, err := CallHelper(map[string]any{"op": "api_token_check", "token": token, "act_as": actAs, "what": what})
	if err != nil {
		return nil, err
	}
	t := asMap(r["token"])
	owner := Owner{str(key(r, "login")), str(key(r, "account")), str(key(r, "role"))}
	var scopes []string
	for _, s := range asList(t["scopes"]) {
		scopes = append(scopes, str(s))
	}
	var expires int64
	if v := t["expires"]; pystr.Truthy(v) {
		expires = pyInt(v)
	}
	c := &Ctx{TokenName: str(getOr(t, "name", "")), TokenID: str(getOr(t, "id", "")), Scopes: scopes,
		Expires: expires, Owner: owner, token: token}
	if a := r["acting_as"]; pystr.Truthy(a) {
		am := asMap(a)
		c.Login, c.Unix, c.Role, c.Actor = str(key(am, "login")), str(key(am, "account")), str(key(am, "role")), owner.Login
		return c, nil
	}
	c.Login, c.Unix, c.Role = owner.Login, owner.Unix, owner.Role
	return c, nil
}

// Authenticate is the caller, from the Bearer token, acting as actAs (nil: the Act-As
// header). ApiError 401 / 403 when refused.
func Authenticate(h http.Header, actAs *string, what string) (*Ctx, error) {
	token := Bearer(h)
	if token == "" {
		return nil, Err(401, "unauthorized", "Send an API token: Authorization: Bearer tg_… "+
			"(make one in Settings → Personal → API tokens).")
	}
	who := header(h, "Act-As")
	if actAs != nil {
		who = *actAs
	}
	return check(token, who, what)
}

// ------------------------------------------------------------------ running a route

func checkFields(schema []Field, values map[string]any, where string, strict, hasSchema bool) error {
	for _, f := range schema {
		v, ok := values[f.Name]
		if !ok || v == nil {
			if f.Required {
				return Err(400, "bad_request", fmt.Sprintf("%s is required (%s).", f.Name, where))
			}
			continue
		}
		if where == "query" {
			s, _ := v.(string)
			if f.Type == "integer" && !queryIntRE.MatchString(s) {
				return Err(400, "bad_request", fmt.Sprintf("%s is a whole number.", f.Name))
			}
			if f.Type == "boolean" {
				switch strings.ToLower(s) {
				case "true", "false", "1", "0":
				default:
					return Err(400, "bad_request", fmt.Sprintf("%s is true or false.", f.Name))
				}
			}
			continue
		}
		if !typeOK(f.Type, v) {
			return Err(400, "bad_request", fmt.Sprintf("%s is %s %s.", f.Name, article(f.Type), f.Type))
		}
	}
	if strict && hasSchema {
		var extra []string
		for k := range values {
			known := false
			for _, f := range schema {
				if f.Name == k {
					known = true
				}
			}
			if !known {
				extra = append(extra, k)
			}
		}
		if len(extra) > 0 {
			sort.Strings(extra)
			names := make([]string, len(schema))
			for i, f := range schema {
				names[i] = f.Name
			}
			takes := strings.Join(names, ", ")
			if takes == "" {
				takes = "no fields"
			}
			return Err(400, "bad_request", fmt.Sprintf("Unknown field %s; this call takes %s.", pystr.Repr(extra[0]), takes))
		}
	}
	return nil
}

var queryIntRE = regexp.MustCompile(`^-?[0-9]{1,12}$`)

// article is "an" before a type starting with a, e, i or o, else "a".
func article(t string) string {
	if t != "" && strings.ContainsRune("aeio", rune(t[0])) {
		return "an"
	}
	return "a"
}

// typeOK is isinstance(v, TYPES[typ]) (an integer is never a bool) for a decoded value.
func typeOK(typ string, v any) bool {
	switch typ {
	case "string":
		_, ok := v.(string)
		return ok
	case "integer":
		return isInt(v)
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "object":
		_, ok := v.(map[string]any)
		return ok
	}
	return true
}

// Run is the route as this caller: scope, fields, the handler; (status, answer).
func Run(c *Ctx, r *Route, params map[string]string, body map[string]any) (int, *pyjson.Ordered, error) {
	if !c.HasScope(r.Scope) {
		return 0, nil, Err(403, "forbidden", fmt.Sprintf("This token (%s) doesn't have the %s scope.", c.TokenName, r.Scope))
	}
	query := map[string]any{}
	for k, v := range params {
		isPath := false
		for _, p := range r.Params {
			if p == k {
				isPath = true
			}
		}
		if !isPath {
			query[k] = v
		}
	}
	if err := checkFields(r.Query, query, "query", false, r.Query != nil); err != nil {
		return 0, nil, err
	}
	if err := checkFields(r.Body, body, "body", true, r.Body != nil); err != nil {
		return 0, nil, err
	}
	p := make(map[string]string, len(params))
	for k, v := range params {
		p[k] = v
	}
	b := make(map[string]any, len(body))
	for k, v := range body {
		b[k] = v
	}
	status, out, err := r.Fn(c, p, b)
	if err != nil {
		return 0, nil, err
	}
	var obj *pyjson.Ordered
	if isList(out) {
		obj = pyjson.NewOrdered("items", out)
	} else {
		obj = ordered(out)
	}
	if c.Actor != "" {
		obj.Set("acting_as", c.Login)
	}
	return status, obj, nil
}

// typeName is an error's kind, as Python's type(e).__name__.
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

// guard runs fn: an ApiError is its answer; anything else is a 500 naming its kind (one
// call fails, not the server).
func guard(fn func() (int, *pyjson.Ordered, error)) (status int, out *pyjson.Ordered) {
	defer func() {
		if p := recover(); p != nil {
			if ae, ok := p.(*ApiError); ok {
				status, out = ae.Status, ae.Body()
				return
			}
			slog.Error("API call failed", "error", fmt.Sprint(p))
			status, out = 500, internal(p)
		}
	}()
	s, o, err := fn()
	if err != nil {
		var ae *ApiError
		if errors.As(err, &ae) {
			return ae.Status, ae.Body()
		}
		slog.Error("API call failed", "error", err.Error())
		return 500, internal(err)
	}
	return s, o
}

func internal(e any) *pyjson.Ordered {
	return pyjson.NewOrdered("error", pyjson.NewOrdered("code", "internal",
		"message", fmt.Sprintf("The call hit an error (%s).", typeName(e))))
}

// SplitPath is (the path under /api/v1, as /a/b with each part still %-escaped; the
// query's values).
func SplitPath(raw string) (string, map[string]string, error) {
	path, q, _ := strings.Cut(raw, "?")
	path, _, _ = strings.Cut(path, "#")
	var parts []string
	if strings.HasPrefix(path, "/") {
		parts = strings.Split(path, "/")[1:]
	} else {
		parts = strings.Split(path, "/")
	}
	if len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	if len(parts) < 2 || strings.ToLower(unquote(parts[0])) != Prefix[0] || strings.ToLower(unquote(parts[1])) != Prefix[1] {
		return "", nil, Err(404, "not_found", "The API is under /api/v1.")
	}
	rest := parts[2:]
	for _, p := range rest {
		if u := unquote(p); p == "" || u == "." || u == ".." {
			return "", nil, Err(404, "not_found", fmt.Sprintf("There is no %s in the API.", path))
		}
	}
	return "/" + strings.Join(rest, "/"), parseQS(q), nil
}

// ParseBody is the request body's JSON object ({} for none).
func ParseBody(body []byte) (map[string]any, error) {
	if len(body) == 0 {
		return map[string]any{}, nil
	}
	if len(body) > MaxBody {
		return nil, Err(400, "bad_request", fmt.Sprintf("The request body is larger than %d KB.", MaxBody/1024))
	}
	v, err := decodeJSON(body)
	if err != nil {
		return nil, Err(400, "bad_request", "The request body isn't JSON.")
	}
	d, ok := v.(map[string]any)
	if !ok {
		return nil, Err(400, "bad_request", "The request body is a JSON object.")
	}
	return d, nil
}

// Dispatch is one call to /api/v1/… : (status, answer). It never fails.
func Dispatch(method, path string, h http.Header, body []byte) (int, *pyjson.Ordered) {
	return guard(func() (int, *pyjson.Ordered, error) {
		rel, query, err := SplitPath(path)
		if err != nil {
			return 0, nil, err
		}
		m := strings.ToUpper(method)
		c, err := Authenticate(h, nil, m+" "+unquote(rel))
		if err != nil {
			return 0, nil, err
		}
		r, values, err := Match(m, rel)
		if err != nil {
			return 0, nil, err
		}
		b, err := ParseBody(body)
		if err != nil {
			return 0, nil, err
		}
		params := map[string]string{}
		for k, v := range query {
			params[k] = v
		}
		for k, v := range values {
			params[k] = v
		}
		return Run(c, r, params, b)
	})
}

// DispatchAs runs a route for a caller Authenticate gave (the MCP server's tools/call).
// params: the path's and query's values; body: the body's fields (nil: the fields of
// params the route's body names are its body). actAs: run this one call as that person.
// via names the caller in the record ("mcp"). It never fails.
func DispatchAs(c *Ctx, r *Route, params map[string]any, body map[string]any, actAs, via string) (int, *pyjson.Ordered) {
	return guard(func() (int, *pyjson.Ordered, error) {
		p := map[string]any{}
		for k, v := range params {
			if k != "act_as" {
				p[k] = v
			}
		}
		var who any = actAs
		if actAs == "" {
			who = or(params["act_as"], "")
		}
		b := body
		if b == nil {
			b = map[string]any{}
			for k := range p {
				if r.Body != nil && fieldIn(r.Body, k) && !paramIn(r.Params, k) {
					b[k] = p[k]
					delete(p, k)
				}
			}
		}
		for _, name := range r.Params {
			v, ok := p[name].(string)
			if !ok || v == "" || strings.Contains(v, "/") || v == "." || v == ".." {
				return 0, nil, Err(400, "bad_request", name+" is required.")
			}
		}
		ps := map[string]string{}
		for k, v := range p {
			switch x := v.(type) {
			case string:
				ps[k] = x
			case bool:
				ps[k] = strings.ToLower(pystr.Str(x))
			default:
				ps[k] = pyjson.String(x)
			}
		}
		concrete := r.Path
		for _, name := range r.Params {
			concrete = strings.ReplaceAll(concrete, "{"+name+"}", ps[name])
		}
		cc := c
		if pystr.Truthy(who) {
			w := str(who)
			mine := ""
			if c.Actor != "" {
				mine = strings.ToLower(c.Login)
			}
			if strings.ToLower(pystr.Strip(w)) != mine {
				var err error
				cc, err = check(c.token, w, pystr.Strip(fmt.Sprintf("%s %s: %s %s", via, r.MCP, r.Method, concrete)))
				if err != nil {
					return 0, nil, err
				}
			}
		}
		return Run(cc, r, ps, b)
	})
}

func fieldIn(fs []Field, name string) bool {
	for _, f := range fs {
		if f.Name == name {
			return true
		}
	}
	return false
}

func paramIn(ps []string, name string) bool {
	for _, p := range ps {
		if p == name {
			return true
		}
	}
	return false
}

// ------------------------------------------------------------------ the framework's own routes

func me(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	login := c.Owner.Login // the token's person: the admin, while acting as someone
	scopes := c.Scopes
	if scopes == nil {
		scopes = []string{}
	}
	return 200, pyjson.NewOrdered("login", c.Login, "unix", c.Unix, "role", c.Role,
		"token", pyjson.NewOrdered("name", c.TokenName, "scopes", scopes, "expires", c.Expires, "login", login)), nil
}

func jobGet(c *Ctx, params map[string]string, body map[string]any) (int, any, error) {
	JobsLock.Lock()
	defer JobsLock.Unlock()
	j, ok := Jobs[params["id"]]
	if !ok || j.login != c.Login {
		return 0, nil, Err(404, "not_found", "There is no such job (jobs are kept an hour after they end, "+
			"and not across a restart of the dashboard).")
	}
	return 200, j.public(), nil
}

func registerCore() {
	MustAdd(Route{Method: "GET", Path: "/me", Scope: "read", Summary: "Who the token belongs to, and who this call runs as.",
		MCP: "whoami", Fn: me})
	MustAdd(Route{Method: "GET", Path: "/jobs/{id}", Scope: "read", Summary: "A background job's state (running, done or failed), " +
		"the end of its output, and its result.", MCP: "get_job", Fn: jobGet})
}

func init() {
	registerCore()
	registerCopies()
	registerSites()
	registerAgents()
	registerChat()
	registerIdentify()
	dashboard.APIDispatch = func(method, rawPath string, h http.Header, body []byte) (int, any) {
		s, o := Dispatch(method, rawPath, h, body)
		return s, o
	}
	dashboard.APIMaxBody = MaxBody
}
