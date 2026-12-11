package groups

// A person's groups (tests/test_core.py's group cases; the cases that go through
// project_add are in internal/helper/projects).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/audit"
	"github.com/treehousetim/tinyguy/internal/config"
	"github.com/treehousetim/tinyguy/internal/helper"
	"github.com/treehousetim/tinyguy/internal/lists"
	"github.com/treehousetim/tinyguy/internal/person"
	"github.com/treehousetim/tinyguy/internal/pyjson"
	"github.com/treehousetim/tinyguy/internal/refused"
	"github.com/treehousetim/tinyguy/internal/testenv"
	"github.com/treehousetim/tinyguy/internal/users"
)

func TestMain(m *testing.M) {
	done := testenv.Isolate()
	code := m.Run()
	done()
	os.Exit(code)
}

type fx struct {
	t      *testing.T
	root   string
	h      *helper.Helper
	calls  [][]string
	audits []string
}

func setup(t *testing.T) *fx {
	f := &fx{t: t, root: t.TempDir()}
	asUser, runAs := person.AsUser, person.RunAs
	t.Cleanup(func() { person.AsUser, person.RunAs = asUser, runAs })
	t.Cleanup(audit.Capture(func(l string) { f.audits = append(f.audits, l) }))
	reg := &users.Registry{Path: filepath.Join(f.root, "users.json"), Users: []*users.User{
		{Login: "pat@example.com", Unix: "pat", Role: "member", Status: "active"},
		{Login: "alice@example.com", Unix: "alice", Role: "admin", Status: "active"}}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	f.h = helper.New()
	f.h.RegistryPath, f.h.ListsDir = reg.Path, filepath.Join(f.root, "lists")
	f.h.HomeOf = func(unix string) (string, error) { return filepath.Join(f.root, "home-"+unix), nil }
	person.RunAs = person.Inline
	person.AsUser = func(unix string, args []string, o person.Opts) (person.Result, error) {
		f.calls = append(f.calls, append([]string{unix}, args...))
		if len(args) > 2 && args[1] == "render" && args[2] == "ungroup" {
			return person.Result{Stdout: "left web in the group's folder\nmoved web-x\n"}, nil
		}
		return person.Result{}, nil
	}
	cs := []config.Project{{Name: "web", Repo: "O/web", Label: "web"}, {Name: "web-x", Repo: "O/web", Label: "web (x)", Branch: "x"},
		{Name: "api", Repo: "O/api", Label: "api"}, {Name: "old", Repo: "O/old", Label: "old", RemovedAt: 5}}
	for _, l := range []lists.PersonalList{{Unix: "pat", Copies: cs}, {Unix: "alice", Copies: cs[:2]}} {
		if _, err := lists.Save(l, f.h.ListsDir); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *fx) do(req helper.Request) (map[string]any, error) {
	resp, err := f.h.Handle(req)
	if err != nil {
		return nil, err
	}
	b, _ := pyjson.Dumps(resp, pyjson.Default)
	var out map[string]any
	return out, json.Unmarshal(b, &out)
}

func (f *fx) must(req helper.Request) map[string]any {
	f.t.Helper()
	r, err := f.do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

func (f *fx) refuses(req helper.Request, want string) {
	f.t.Helper()
	_, err := f.do(req)
	if !refused.Is(err) || !strings.Contains(err.Error(), want) {
		f.t.Fatalf("%v: %v", req, err)
	}
}

func (f *fx) list(unix string) lists.PersonalList {
	l, err := lists.Load(unix, f.h.ListsDir)
	if err != nil {
		f.t.Fatal(err)
	}
	return l
}

func eq(t *testing.T, got, want any, why ...string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v: got %#v, want %#v", why, got, want)
	}
}

func TestGroupSlug(t *testing.T) {
	for label, want := range map[string]string{"Both webs": "both-webs", "  The Shop!! ": "the-shop", "***": "group",
		"": "group", strings.Repeat("ab ", 20): "ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-a"} {
		eq(t, GroupSlug(label), want, label)
	}
}

func TestGroupsMoveOnlyTheirOwnCopies(t *testing.T) { // M3
	f := setup(t)
	r := f.must(helper.Request{"op": "group_create", "login": "pat@example.com", "label": "G", "projects": []any{"web", "web-x"}})
	eq(t, []any{r["ok"], r["name"], r["label"], r["notes"]}, []any{true, "g", "G", []any{}})
	for _, c := range f.calls {
		eq(t, c[0], "pat", "render runs as them only")
	}
	eq(t, f.calls[len(f.calls)-1][2:], []string{"render", "workspace", "g"})
	eq(t, f.list("pat").Groups[0].Name, "g")
	eq(t, len(f.list("alice").Groups), 0)
	eq(t, f.audits[0], "group create g ['web', 'web-x'] account=pat by=pat@example.com")
	f.calls = nil
	r = f.must(helper.Request{"op": "group_remove", "login": "pat@example.com", "name": "g"})
	eq(t, r["notes"], []any{"left web in the group's folder"})
	eq(t, f.calls, [][]string{{"pat", f.calls[0][1], "render", "ungroup", "g", "web", "web-x"}})
	eq(t, len(f.list("pat").Groups), 0)
}

func TestGroupRules(t *testing.T) {
	f := setup(t)
	create := func(label string, ps ...any) helper.Request {
		return helper.Request{"op": "group_create", "login": "pat@example.com", "label": label, "projects": ps}
	}
	f.refuses(create("x", "web"), "a group needs two or more of your copies")
	f.refuses(create("x", "web", "web"), "a group needs two or more of your copies")
	f.refuses(create("x", "web", "nope"), "a group needs two or more of your copies")
	f.refuses(create("x", "web", "old"), "removed (Keep brings it back first): old")
	r := f.must(create("", "web", "web-x"))
	eq(t, []any{r["name"], r["label"]}, []any{"group", "Group"})
	f.refuses(create("y", "web", "api"), "already in a group: web (in Group)")
	upd := func(kv ...string) helper.Request {
		req := helper.Request{"op": "group_update", "login": "pat@example.com", "name": "group"}
		for i := 0; i+1 < len(kv); i += 2 {
			req[kv[i]] = kv[i+1]
		}
		return req
	}
	f.refuses(upd("add", "nope"), "you have no copy called nope")
	f.refuses(upd("add", "old"), "old is removed: Keep brings it back first")
	f.refuses(upd("remove", "api"), "api isn't in Group")
	f.must(upd("add", "api"))
	f.calls = nil
	f.must(upd("remove", "web-x"))
	eq(t, f.calls[0][1:3], []string{"bash", "-c"}, "their copy moves back out, as them")
	eq(t, f.calls[0][4:], []string{"out", "group", "web-x"})
	r = f.must(upd("label", "Shop"))
	w := f.list("pat").Group("shop")
	eq(t, []any{r["name"], w.Label, w.Formerly, len(w.Members)}, []any{"shop", "Shop", []string{"group"}, 2})
	r = f.must(helper.Request{"op": "group_update", "login": "pat@example.com", "name": "shop", "label": "Group"})
	eq(t, []any{r["name"], f.list("pat").Group("group").Formerly}, []any{"group", []string{"shop"}}, "a former name taken back")
	f.refuses(helper.Request{"op": "group_update", "login": "pat@example.com", "name": "nope"}, "no group called nope")
	f.refuses(helper.Request{"op": "group_remove", "login": "alice@example.com", "name": "group"}, "no group called group")
	// a folder already in their ~/projects isn't taken for a group's name
	os.MkdirAll(filepath.Join(f.root, "home-pat", "projects", "two"), 0o755)
	f.must(helper.Request{"op": "group_remove", "login": "pat@example.com", "name": "group"})
	eq(t, f.must(create("Two", "web", "api"))["name"], "two-2")
}

// test_rcnames_ops.py GroupUpdate.test_keeps_rc_name: editing a group keeps the
// name part its person chose for its Remote Control session.
func TestGroupUpdateKeepsRCName(t *testing.T) {
	f := setup(t)
	f.must(helper.Request{"op": "group_create", "login": "pat@example.com", "label": "Shop", "projects": []any{"web", "web-x"}})
	l, err := f.list("pat").WithRCName("shop", "Store")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lists.Save(l, f.h.ListsDir); err != nil {
		t.Fatal(err)
	}
	f.must(helper.Request{"op": "group_update", "login": "pat@example.com", "name": "shop", "label": "Shop 2", "add": "api"})
	w := f.list("pat").Groups[0]
	var ms []string
	for _, m := range w.Members {
		ms = append(ms, m.Name)
	}
	eq(t, []any{w.Label, w.RCName, ms}, []any{"Shop 2", "Store", []string{"web", "web-x", "api"}})
}
