package openapi

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/treehousetim/tinyguy/internal/apiv1"
	"github.com/treehousetim/tinyguy/internal/cli"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

// spec/api-v1.openapi.json (OpenAPI 3.1) from the API's route registry:
//
//	tinyguy openapi           write spec/api-v1.openapi.json
//	tinyguy openapi --check   exit 1 when the committed file differs
//
// The registry is internal/apiv1's ROUTES, filled by that package's init functions. Each
// route has method,
// path, scope, summary, mcp, body and query; a body or query field is (type, required,
// description). The file is written byte for byte as the Python's tools/openapi.py wrote
// it (json.dumps(..., indent=2, sort_keys=True) and a newline).

// Field is a body or query field: its JSON type ("string", "integer", "boolean", ...),
// whether it is required, and what it is.
type Field struct {
	Type        string
	Required    bool
	Description string
}

// Route is one API route as the registry has it.
type Route struct {
	Method  string // GET, POST, PUT, PATCH, DELETE
	Path    string // under /api/v1: "/copies/{name}"
	Scope   string
	Summary string
	MCP     string // the MCP tool's name, "" for none
	Body    map[string]Field
	Query   map[string]Field
}

// Routes is the API's routes: internal/apiv1's registry (tests: routes of their own).
var Routes = func() []Route { return FromAPI(apiv1.Routes()) }

// FromAPI is the registry's routes as this generator reads them.
func FromAPI(rs []*apiv1.Route) []Route {
	out := make([]Route, 0, len(rs))
	for _, r := range rs {
		out = append(out, Route{Method: r.Method, Path: r.Path, Scope: r.Scope, Summary: r.Summary, MCP: r.MCP,
			Body: fields(r.Body), Query: fields(r.Query)})
	}
	return out
}

func fields(fs []apiv1.Field) map[string]Field {
	if len(fs) == 0 {
		return nil
	}
	out := make(map[string]Field, len(fs))
	for _, f := range fs {
		out[f.Name] = Field{Type: f.Type, Required: f.Required, Description: f.Desc}
	}
	return out
}

// Out is the file this writes (tests: one of their own).
var Out = filepath.Join(config.RepoRoot, "spec", "api-v1.openapi.json")

// PathParams describes the path parameters the routes use.
var PathParams = map[string]string{
	"name":  "The copy's name, or a group's name.",
	"agent": "claude, codex, grok or agy, among the agents an admin turned on.",
	"id":    "The job's id.",
}

type errorCode struct{ status, code, text string }

// errorCodes are the API's error answers, in status order.
var errorCodes = []errorCode{
	{"400", "bad_request", "A field is missing or has the wrong type."},
	{"401", "unauthorized", "No token, or a token that is unknown, expired or revoked."},
	{"403", "forbidden", "The token lacks the endpoint's scope, or Act-As isn't allowed."},
	{"404", "not_found", "No such endpoint, copy, agent or job."},
	{"409", "conflict", "The copy's state doesn't allow it."},
	{"422", "refused", "The account helper refused it; the message is its reason, as it gave it."},
	{"503", "unavailable", "A part of the machine the call needs isn't running."},
}

var (
	wordRE  = regexp.MustCompile(`[A-Za-z]+`)
	paramRE = regexp.MustCompile(`\{(\w+)\}`)
)

func schema(f Field) map[string]any {
	out := map[string]any{"type": f.Type}
	if f.Description != "" {
		out["description"] = f.Description
	}
	return out
}

// capitalize is Python's str.capitalize: the first letter upper case, the rest lower.
func capitalize(w string) string {
	if w == "" {
		return w
	}
	return strings.ToUpper(w[:1]) + strings.ToLower(w[1:])
}

// OperationID is the route's MCP tool name, else its method and the path's words
// ("get" + "CopiesNameStatus").
func OperationID(r Route) string {
	if r.MCP != "" {
		return r.MCP
	}
	var b strings.Builder
	b.WriteString(strings.ToLower(r.Method))
	for _, w := range wordRE.FindAllString(r.Path, -1) {
		b.WriteString(capitalize(w))
	}
	return b.String()
}

func sortedKeys(m map[string]Field) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Build is the OpenAPI document for these routes.
func Build(routes []Route) map[string]any {
	rs := append([]Route(nil), routes...)
	sort.SliceStable(rs, func(i, j int) bool {
		if rs[i].Path != rs[j].Path {
			return rs[i].Path < rs[j].Path
		}
		return rs[i].Method < rs[j].Method
	})
	paths := map[string]any{}
	for _, r := range rs {
		params := []any{map[string]any{"$ref": "#/components/parameters/ActAs"}}
		op := map[string]any{
			"operationId": OperationID(r),
			"summary":     r.Summary,
			"security":    []any{map[string]any{"bearer": []any{r.Scope}}},
		}
		if r.MCP != "" {
			op["x-mcp-tool"] = r.MCP
		}
		for _, m := range paramRE.FindAllStringSubmatch(r.Path, -1) {
			p := map[string]any{"name": m[1], "in": "path", "required": true, "schema": map[string]any{"type": "string"}}
			if d, ok := PathParams[m[1]]; ok {
				p["description"] = d
			}
			params = append(params, p)
		}
		for _, name := range sortedKeys(r.Query) {
			f := r.Query[name]
			p := map[string]any{"name": name, "in": "query", "required": f.Required, "schema": schema(f)}
			if f.Description != "" {
				p["description"] = f.Description
			}
			params = append(params, p)
		}
		op["parameters"] = params
		if len(r.Body) > 0 {
			props := map[string]any{}
			req := []any{}
			for _, name := range sortedKeys(r.Body) {
				props[name] = schema(r.Body[name])
				if r.Body[name].Required {
					req = append(req, name)
				}
			}
			s := map[string]any{"type": "object", "properties": props}
			if len(req) > 0 {
				s["required"] = req
			}
			op["requestBody"] = map[string]any{"required": len(req) > 0,
				"content": map[string]any{"application/json": map[string]any{"schema": s}}}
		}
		responses := map[string]any{"200": map[string]any{"description": "The result, as JSON.",
			"content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"type": "object"}}}}}
		for _, e := range errorCodes {
			responses[e.status] = map[string]any{"$ref": "#/components/responses/E" + e.status}
		}
		op["responses"] = responses
		key := "/api/v1" + r.Path
		item, _ := paths[key].(map[string]any)
		if item == nil {
			item = map[string]any{}
			paths[key] = item
		}
		item[strings.ToLower(r.Method)] = op
	}

	responses := map[string]any{}
	codes := []any{}
	for _, e := range errorCodes {
		responses["E"+e.status] = map[string]any{
			"description": e.code + ": " + e.text,
			"content":     map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/Error"}}}}
		codes = append(codes, e.code)
	}
	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":   "Tiny Guy API",
			"version": "1",
			"description": "Your copies, branches, sites, checks, errors and agents. Reachable from " +
				"tailnet devices only. Each call carries a personal API token. An admin's " +
				"token may send Act-As to run one call as another person. Routes that " +
				"start long work answer 202 with {job}; read it at /api/v1/jobs/{id}.",
			"license": map[string]any{"name": "MIT"},
		},
		"servers": []any{map[string]any{"url": "https://{dashboard}", "variables": map[string]any{
			"dashboard": map[string]any{"default": "dev.example.com", "description": "Your dashboard's address."}}}},
		"security": []any{map[string]any{"bearer": []any{}}},
		"paths":    paths,
		"components": map[string]any{
			"securitySchemes": map[string]any{"bearer": map[string]any{
				"type": "http", "scheme": "bearer",
				"description": "A personal API token (tg_...) from Settings > Personal > API tokens. " +
					"Scopes: read, control, agents, admin (admin has no endpoints yet)."}},
			"parameters": map[string]any{"ActAs": map[string]any{
				"name": "Act-As", "in": "header", "required": false, "schema": map[string]any{"type": "string"},
				"description": "An admin's token only: run this call as this person (their login). " +
					"Refused for another admin, a revoked person or a login without an " +
					"account. Audited; the response carries acting_as."}},
			"schemas": map[string]any{"Error": map[string]any{
				"type": "object", "required": []any{"error"},
				"properties": map[string]any{"error": map[string]any{"type": "object", "required": []any{"code", "message"},
					"properties": map[string]any{
						"code":    map[string]any{"type": "string", "enum": codes},
						"message": map[string]any{"type": "string"}}}}}},
			"responses": responses,
		},
	}
}

// Render is the file's text for these routes.
func Render(routes []Route) (string, error) {
	b, err := pyjson.Dumps(Build(routes), pyjson.Options{Indent: 2, SortKeys: true, ASCII: true})
	if err != nil {
		return "", err
	}
	return string(b) + "\n", nil
}

func init() {
	cli.Register(cli.Command{Name: "openapi", Help: "write spec/api-v1.openapi.json from the API's routes (--check: exit 1 when it differs)", Run: Main})
}

// Main is `tinyguy openapi [--check]`.
func Main(args []string, stdout, stderr io.Writer) int {
	text, err := Render(Routes())
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	rel, err := filepath.Rel(config.RepoRoot, Out)
	if err != nil || strings.HasPrefix(rel, "..") {
		rel = Out
	}
	for _, a := range args {
		if a == "--check" {
			b, err := os.ReadFile(Out)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				fmt.Fprintln(stderr, err)
				return 1
			}
			if err != nil || string(b) != text {
				fmt.Fprintf(stdout, "%s is out of date: run tinyguy openapi\n", rel)
				return 1
			}
			return 0
		}
	}
	if err := os.WriteFile(Out, []byte(text), 0o644); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s\n", rel)
	return 0
}
