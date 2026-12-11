// API v1, your copies and their git (tests/test_api_v1_copies.py's Api): each endpoint
// sends the helper op it should, with the person's copy name only, and removing a copy
// answers with counts and never the work itself, also while an admin acts as the person.
// (Its Git class tests internal/copygit, in that package.)
package apiv1_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/apiv1"
	"github.com/treehousetim/tinyguy/internal/apiv1/apiv1test"
	"github.com/treehousetim/tinyguy/internal/pyjson"
)

// j is a JSON literal as the helper's decoded answer.
func j(s string) map[string]any {
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	var m map[string]any
	if err := d.Decode(&m); err != nil {
		panic(err)
	}
	return m
}

const (
	copiesLIST = `{"ok": true, "copies": [
	  {"name": "app", "repo": "o/app", "branch": "", "label": "App", "origin": "catalog", "added": 1},
	  {"name": "old", "repo": "o/old", "branch": "", "label": "Old", "origin": "catalog", "added": 1, "removed_at": 5},
	  {"name": "lib", "repo": "o/lib", "branch": "dev", "label": "Lib", "origin": "github", "added": 2}],
	  "groups": [{"name": "g", "label": "G", "copies": ["lib"]}]}`
	copiesLIVE = `{"ok": true, "copies": {
	  "app": {"exists": true, "ref": "main", "changed": 2, "commit": "abc x", "serve": "active", "site": "https://a.example"},
	  "old": {"exists": false}, "lib": {"exists": true, "ref": "dev", "changed": 0, "serve": "inactive"}}}`
	copiesGIT = `{"ok": true, "copies": {"app": {"branch": "main", "ahead": 3, "unpushed": 3,
	  "last_commit": {"hash": "abc", "subject": "x", "when": 9}}}}`
	copiesBLOCK = `{"ok": true, "exists": true, "git": true, "working": 2, "branches": {"main": 3}, "stash": 1, "blocked": true,
	  "files": ["secret.txt"]}`
)

type copiesAPI struct {
	tb         *apiv1test.Backend
	blocked    bool
	tok, admin string
}

func (a *copiesAPI) fake(p map[string]any) map[string]any {
	switch p["op"] {
	case "my_list":
		return j(copiesLIST)
	case "copies":
		return j(copiesLIVE)
	case "copies_git":
		return j(copiesGIT)
	case "copy_blockers":
		if a.blocked {
			return j(copiesBLOCK)
		}
		return j(`{"ok": true, "exists": true, "git": true, "working": 0, "branches": {}, "stash": 0, "blocked": false}`)
	case "copy_remove":
		return j(`{"ok": true, "removed_at": 100, "cleanup": {"delete_on": 200}}`)
	case "project_add":
		return map[string]any{"ok": true, "name": "app-2", "repo": "o/app", "branch": p["branch"]}
	case "clone":
		return j(`{"ok": true, "started": true}`)
	case "git_status":
		return j(`{"ok": true, "branch": "main", "detached": false, "upstream": "origin/main", "ahead": 3, "behind": 0,
		  "files": [{"path": "a", "status": "modified"}], "changed": 1, "truncated": false, "unpushed": {"main": 3}, "stash": 0}`)
	case "branches":
		return map[string]any{"ok": true, "repo": p["repo"], "default": "main", "branches": []any{map[string]any{"name": "main"}}}
	case "git_branch", "git_checkout":
		return map[string]any{"ok": true, "branch": p["branch"]}
	case "git_pull":
		return j(`{"ok": true, "branch": "main", "changed": true, "output": "Fast-forward"}`)
	}
	return map[string]any{"ok": true}
}

func newCopiesAPI(t *testing.T) *copiesAPI {
	a := &copiesAPI{}
	a.tb = apiv1test.New(a.fake).Install()
	t.Cleanup(a.tb.Uninstall)
	a.tok = a.tb.Token("a@x.com", nil, "", "", 0)
	a.admin = a.tb.Token("root@x.com", nil, "adm", "admin", 0)
	return a
}

func (a *copiesAPI) call(t *testing.T, method, path string, body any, tok, actAs string) (int, map[string]any) {
	t.Helper()
	if tok == "" {
		tok = a.tok
	}
	h := apiv1test.Bearer(tok)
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

func n(v any) float64 { f, _ := v.(float64); return f }

func TestCopiesList(t *testing.T) {
	a := newCopiesAPI(t)
	st, out := a.call(t, "GET", "/copies", nil, "", "")
	if st != 200 {
		t.Fatal(st, out)
	}
	by := map[string]map[string]any{}
	var names []string
	for _, c := range out["copies"].([]any) {
		m := c.(map[string]any)
		by[m["name"].(string)] = m
		names = append(names, m["name"].(string))
	}
	if !reflect.DeepEqual(names, []string{"app", "old", "lib"}) {
		t.Fatalf("order %v", names)
	}
	app := by["app"]
	if n(app["dirty"]) != 2 || n(app["ahead"]) != 3 || app["last_commit"].(map[string]any)["subject"] != "x" {
		t.Fatalf("app %v", app)
	}
	if !reflect.DeepEqual(app["site"], map[string]any{"state": "active", "url": "https://a.example"}) {
		t.Fatalf("site %v", app["site"])
	}
	if by["lib"]["group"] != "g" || n(by["old"]["removed_at"]) != 5 || by["old"]["cloned"] != false {
		t.Fatalf("lib/old %v %v", by["lib"], by["old"])
	}
}

func TestCopiesGetOne(t *testing.T) {
	a := newCopiesAPI(t)
	st, out := a.call(t, "GET", "/copies/app", nil, "", "")
	if st != 200 || n(out["status"].(map[string]any)["ahead"]) != 3 {
		t.Fatal(st, out)
	}
	if st, _ := a.call(t, "GET", "/copies/nope", nil, "", ""); st != 404 {
		t.Fatal(st)
	}
	_, out = a.call(t, "GET", "/copies/old", nil, "", "") // not cloned: no git ask
	if _, ok := out["status"]; ok {
		t.Fatal("status of a copy that isn't cloned")
	}
}

func TestCopiesCreateRunsAJob(t *testing.T) {
	a := newCopiesAPI(t)
	st, out := a.call(t, "POST", "/copies", map[string]any{"from": "catalog", "repo": "o/app", "branch": "dev"}, "", "")
	if st != 202 || out["name"] != "app-2" || out["job"] == nil {
		t.Fatal(st, out)
	}
	var add map[string]any
	for _, c := range a.tb.Calls() {
		if c["op"] == "project_add" {
			add = c
		}
	}
	if add["from"] != "catalog" || add["repo"] != "o/app" || add["branch"] != "dev" {
		t.Fatalf("project_add %v", add)
	}
	if st, _ := a.call(t, "POST", "/copies", map[string]any{"from": "x", "repo": "o/app"}, "", ""); st != 400 {
		t.Fatal(st)
	}
	if st, _ := a.call(t, "POST", "/copies", map[string]any{"from": "list"}, "", ""); st != 400 {
		t.Fatal(st)
	}
}

func TestCopiesScopes(t *testing.T) {
	a := newCopiesAPI(t)
	ro := a.tb.Token("a@x.com", []string{"read"}, "ro", "", 0)
	if st, _ := a.call(t, "GET", "/copies", nil, ro, ""); st != 200 {
		t.Fatal(st)
	}
	for _, c := range []struct{ m, p string }{{"POST", "/copies/app/pull"}, {"DELETE", "/copies/app"}, {"POST", "/copies/app/checkout"}} {
		var body any = map[string]any{}
		if strings.Contains(c.p, "checkout") {
			body = map[string]any{"branch": "x"}
		}
		if st, _ := a.call(t, c.m, c.p, body, ro, ""); st != 403 {
			t.Errorf("%s: %d", c.p, st)
		}
	}
}

func TestCopiesDelete(t *testing.T) {
	a := newCopiesAPI(t)
	st, out := a.call(t, "DELETE", "/copies/app", nil, "", "")
	if st != 200 || !reflect.DeepEqual(out, map[string]any{"removed": true, "removed_at": 100.0, "delete_on": 200.0}) {
		t.Fatal(st, out)
	}
	if ops := a.tb.Ops(); !reflect.DeepEqual(ops, []string{"copy_blockers", "copy_remove"}) {
		t.Fatal(ops)
	}
}

func TestCopiesDeleteBlockedIsCountsOnly(t *testing.T) {
	a := newCopiesAPI(t)
	a.blocked = true
	h := apiv1test.Bearer(a.tok)
	st, raw := apiv1.Dispatch("DELETE", "/api/v1/copies/app", h, nil)
	text := string(pyjson.MustDumps(raw, pyjson.Default))
	out := asJSON(t, raw)
	if st != 409 || errCode(t, raw) != "blocked" {
		t.Fatal(st, out)
	}
	if !reflect.DeepEqual(out["blockers"], map[string]any{"git": true, "working": 2.0, "unpushed": map[string]any{"main": 3.0}, "stash": 1.0}) {
		t.Fatalf("blockers %v", out["blockers"])
	}
	if strings.Contains(text, "secret.txt") {
		t.Fatal("a file's name in the answer")
	}
	// The extra keys come before "error", as the Python's {**extra, "error": …}.
	if !strings.HasPrefix(text, `{"blockers": `) {
		t.Fatalf("order: %s", text)
	}
	for _, op := range a.tb.Ops() {
		if op == "copy_remove" {
			t.Fatal("copy_remove asked")
		}
	}
}

func TestCopiesDeleteActingAsAsksNothingPersonOnly(t *testing.T) {
	a := newCopiesAPI(t)
	a.tb.AddPerson("a@x.com", "", "", "")
	a.blocked = true
	st, out := a.call(t, "DELETE", "/copies/app", nil, a.admin, "a@x.com")
	if st != 409 || n(out["blockers"].(map[string]any)["working"]) != 2 || out["acting_as"] != nil {
		// an ApiError's body has no acting_as (Run adds it to answers only)
		t.Fatal(st, out)
	}
	for _, op := range a.tb.Ops() {
		if op == "copy_check" {
			t.Fatal("copy_check asked")
		}
	}
}

func TestCopiesStatusBranchesCheckoutPull(t *testing.T) {
	a := newCopiesAPI(t)
	st, out := a.call(t, "GET", "/copies/app/status", nil, "", "")
	if st != 200 || !reflect.DeepEqual(out["files"], []any{map[string]any{"path": "a", "status": "modified"}}) ||
		!reflect.DeepEqual(out["unpushed"], map[string]any{"main": 3.0}) {
		t.Fatal(st, out)
	}
	if _, ok := out["ok"]; ok {
		t.Fatal("ok in the status")
	}
	st, out = a.call(t, "GET", "/copies/app/branches", nil, "", "")
	if st != 200 || out["current"] != "main" || out["default"] != "main" {
		t.Fatal(st, out)
	}
	for _, c := range a.tb.Calls() {
		if c["op"] == "branches" && c["repo"] != "o/app" {
			t.Fatalf("branches asked for %v", c["repo"])
		}
	}
	if st, _ := a.call(t, "GET", "/copies/nope/branches", nil, "", ""); st != 404 {
		t.Fatal(st)
	}
	st, out = a.call(t, "POST", "/copies/app/branches", map[string]any{"branch": "feat", "from": "main"}, "", "")
	if st != 201 || !reflect.DeepEqual(out, map[string]any{"branch": "feat"}) {
		t.Fatal(st, out)
	}
	for _, c := range a.tb.Calls() {
		if c["op"] == "git_branch" && (c["name"] != "app" || c["branch"] != "feat" || c["from"] != "main") {
			t.Fatalf("git_branch %v", c)
		}
	}
	if st, _ := a.call(t, "POST", "/copies/app/branches", map[string]any{}, "", ""); st != 400 {
		t.Fatal(st)
	}
	st, out = a.call(t, "POST", "/copies/app/checkout", map[string]any{"branch": "dev"}, "", "")
	if st != 200 || !reflect.DeepEqual(out, map[string]any{"branch": "dev"}) {
		t.Fatal(st, out)
	}
	if st, _ := a.call(t, "POST", "/copies/app/checkout", map[string]any{}, "", ""); st != 400 {
		t.Fatal(st)
	}
	st, out = a.call(t, "POST", "/copies/app/pull", nil, "", "")
	if st != 200 || out["changed"] != true || out["output"] != "Fast-forward" {
		t.Fatal(st, out)
	}
}

func TestCopiesHelperRefusal(t *testing.T) {
	a := newCopiesAPI(t)
	a.tb.SetFake(func(map[string]any) map[string]any {
		return map[string]any{"ok": false, "error": "this copy has uncommitted changes"}
	})
	st, out := a.call(t, "POST", "/copies/app/branches", map[string]any{"branch": "x"}, "", "")
	e := out["error"].(map[string]any)
	if st != 400 || e["code"] != "refused" || !strings.Contains(e["message"].(string), "uncommitted") {
		t.Fatal(st, out)
	}
}
