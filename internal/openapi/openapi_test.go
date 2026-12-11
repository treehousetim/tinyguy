package openapi

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// spec/api-v1.openapi.json is what Render makes from the route registry
// (tests/test_openapi.py): internal/apiv1's routes, rendered, are the committed file byte
// for byte. The routes read back out of the committed file give the file again too: the
// generator writes what the Python's tools/openapi.py wrote.

func TestCommittedFileMatchesRegistry(t *testing.T) {
	got, err := Render(Routes())
	if err != nil {
		t.Fatal(err)
	}
	if b := committed(t); got != string(b) {
		i := 0
		for i < len(got) && i < len(b) && got[i] == b[i] {
			i++
		}
		lo := max(0, i-200)
		t.Fatalf("run tinyguy openapi: differs at byte %d:\nregistry  %q\ncommitted %q", i,
			got[lo:min(len(got), i+200)], string(b[lo:min(len(b), i+200)]))
	}
}

func TestEveryRouteIsInTheFile(t *testing.T) {
	var spec struct {
		Paths map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(committed(t), &spec); err != nil {
		t.Fatal(err)
	}
	routes := Routes()
	if len(routes) == 0 {
		t.Fatal("no routes in the registry")
	}
	for _, r := range routes {
		if _, ok := spec.Paths["/api/v1"+r.Path][strings.ToLower(r.Method)]; !ok {
			t.Errorf("%s %s isn't in the file", r.Method, r.Path)
		}
	}
}

func committed(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(Out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// routesFromSpec reads the routes back out of an OpenAPI file Render wrote.
func routesFromSpec(t *testing.T, b []byte) []Route {
	t.Helper()
	var spec struct {
		Paths map[string]map[string]struct {
			Summary  string                `json:"summary"`
			MCP      string                `json:"x-mcp-tool"`
			Security []map[string][]string `json:"security"`
			Params   []struct {
				Name     string `json:"name"`
				In       string `json:"in"`
				Required bool   `json:"required"`
				Schema   struct {
					Type        string `json:"type"`
					Description string `json:"description"`
				} `json:"schema"`
			} `json:"parameters"`
			Body *struct {
				Content map[string]struct {
					Schema struct {
						Properties map[string]struct {
							Type        string `json:"type"`
							Description string `json:"description"`
						} `json:"properties"`
						Required []string `json:"required"`
					} `json:"schema"`
				} `json:"content"`
			} `json:"requestBody"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}
	var out []Route
	for path, ops := range spec.Paths {
		for method, op := range ops {
			r := Route{Method: strings.ToUpper(method), Path: strings.TrimPrefix(path, "/api/v1"), Summary: op.Summary,
				MCP: op.MCP, Scope: op.Security[0]["bearer"][0]}
			for _, p := range op.Params {
				if p.In == "query" {
					if r.Query == nil {
						r.Query = map[string]Field{}
					}
					r.Query[p.Name] = Field{p.Schema.Type, p.Required, p.Schema.Description}
				}
			}
			if op.Body != nil {
				s := op.Body.Content["application/json"].Schema
				r.Body = map[string]Field{}
				for name, f := range s.Properties {
					req := false
					for _, x := range s.Required {
						req = req || x == name
					}
					r.Body[name] = Field{f.Type, req, f.Description}
				}
			}
			out = append(out, r)
		}
	}
	return out
}

func TestFileIsValidOpenAPI31(t *testing.T) {
	var spec map[string]any
	if err := json.Unmarshal(committed(t), &spec); err != nil {
		t.Fatal(err)
	}
	if spec["openapi"] != "3.1.0" {
		t.Errorf("openapi %v", spec["openapi"])
	}
	if p, _ := spec["paths"].(map[string]any); len(p) == 0 {
		t.Error("no paths")
	}
}

func TestRenderGivesTheCommittedFile(t *testing.T) {
	b := committed(t)
	routes := routesFromSpec(t, b)
	if len(routes) < 10 {
		t.Fatalf("%d routes", len(routes))
	}
	got, err := Render(routes)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(b) {
		i := 0
		for i < len(got) && i < len(b) && got[i] == b[i] {
			i++
		}
		lo := max(0, i-200)
		t.Fatalf("differs at byte %d:\nrendered  %q\ncommitted %q", i, got[lo:min(len(got), i+200)], string(b[lo:min(len(b), i+200)]))
	}
}

func TestOperationID(t *testing.T) {
	for _, c := range []struct {
		r    Route
		want string
	}{
		{Route{Method: "GET", Path: "/copies/{name}/status"}, "getCopiesNameStatus"},
		{Route{Method: "POST", Path: "/me", MCP: "who_am_i"}, "who_am_i"},
		{Route{Method: "DELETE", Path: "/copies/{name}/site-log"}, "deleteCopiesNameSiteLog"},
		{Route{Method: "GET", Path: "/APIs/v2x"}, "getApisVX"},
	} {
		if got := OperationID(c.r); got != c.want {
			t.Errorf("%v: %s", c.r, got)
		}
	}
}

func TestBuild(t *testing.T) {
	routes := []Route{
		{Method: "POST", Path: "/copies/{name}/agents/{agent}", Scope: "agents", Summary: "Start → or stop.", MCP: "agent_power",
			Body: map[string]Field{"action": {"string", true, "start or stop"}, "note": {"string", false, ""}}},
		{Method: "GET", Path: "/jobs/{id}", Scope: "read", Summary: "A job.",
			Query: map[string]Field{"lines": {"integer", false, "how many"}, "all": {"boolean", true, ""}}},
		{Method: "GET", Path: "/copies/{name}/agents/{agent}", Scope: "read", Summary: "One agent.",
			Body: map[string]Field{"x": {"string", false, ""}}},
	}
	text, err := Render(routes)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, `"summary": "Start \u2192 or stop."`) {
		t.Error("not ASCII")
	}
	var spec map[string]any
	json.Unmarshal([]byte(text), &spec)
	paths := spec["paths"].(map[string]any)
	item := paths["/api/v1/copies/{name}/agents/{agent}"].(map[string]any)
	post := item["post"].(map[string]any)
	if post["x-mcp-tool"] != "agent_power" || post["operationId"] != "agent_power" {
		t.Errorf("post %v", post)
	}
	params := post["parameters"].([]any)
	if len(params) != 3 || params[1].(map[string]any)["description"] != PathParams["name"] ||
		params[2].(map[string]any)["description"] != PathParams["agent"] {
		t.Errorf("params %v", params)
	}
	rb := post["requestBody"].(map[string]any)
	s := rb["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
	if rb["required"] != true || len(s["required"].([]any)) != 1 {
		t.Errorf("body %v", rb)
	}
	if _, ok := s["properties"].(map[string]any)["note"].(map[string]any)["description"]; ok {
		t.Error("an empty description is left out")
	}
	get := item["get"].(map[string]any)
	if rb := get["requestBody"].(map[string]any); rb["required"] != false {
		t.Errorf("optional body %v", rb)
	}
	q := paths["/api/v1/jobs/{id}"].(map[string]any)["get"].(map[string]any)["parameters"].([]any)
	if q[2].(map[string]any)["name"] != "all" || q[3].(map[string]any)["name"] != "lines" ||
		q[2].(map[string]any)["required"] != true {
		t.Errorf("query %v", q)
	}
	if len(post["responses"].(map[string]any)) != 8 {
		t.Error("responses")
	}
}

func TestCommand(t *testing.T) {
	old, oldRoutes := Out, Routes
	t.Cleanup(func() { Out, Routes = old, oldRoutes })
	var out, errb bytes.Buffer
	routes := routesFromSpec(t, committed(t))
	Routes = func() []Route { return routes }
	Out = filepath.Join(t.TempDir(), "api-v1.openapi.json")
	if rc := Main([]string{"--check"}, &out, &errb); rc != 1 || !strings.HasSuffix(out.String(), " is out of date: run tinyguy openapi\n") {
		t.Fatalf("check without a file: %d %q", rc, out.String())
	}
	out.Reset()
	if rc := Main(nil, &out, &errb); rc != 0 || !strings.HasPrefix(out.String(), "wrote ") {
		t.Fatalf("write: %d %q %q", rc, out.String(), errb.String())
	}
	if b, _ := os.ReadFile(Out); !bytes.Equal(b, committed(t)) && !bytes.Equal(b, mustRead(t, old)) {
		t.Error("written file differs")
	}
	out.Reset()
	if rc := Main([]string{"--check"}, &out, &errb); rc != 0 || out.Len() != 0 {
		t.Fatalf("check: %d %q", rc, out.String())
	}
}

func mustRead(t *testing.T, p string) []byte {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
