package lists

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/treehousetim/tinyguy/internal/config"
)

func P(name, repo, label string) config.Project {
	return config.Project{Name: name, Repo: repo, Label: label}
}

func sample(unix string) PersonalList {
	web := P("web", "Org/web", "Web")
	web.Origin, web.Added = "catalog", 1
	api := P("api", "Org/api", "api")
	api.Origin = "catalog"
	web2 := P("web-2", "org/WEB", "web (next)")
	web2.Branch, web2.Origin = "next", "list"
	solo := P("solo", "Other/solo", "solo")
	solo.Origin = "github"
	copies := []config.Project{web, api, web2, solo}
	return PersonalList{unix, copies, []config.Workspace{{Name: "shop", Label: "Shop", Members: []config.Project{api, web2}, Catalog: "shop"}}, nil}
}

func names(ps []config.Project) []string {
	out := []string{}
	for _, p := range ps {
		out = append(out, p.Name)
	}
	return out
}

func TestAccessors(t *testing.T) {
	l := sample("alice")
	if p, err := l.Copy("api"); err != nil || p.Repo != "Org/api" {
		t.Fatal(p, err)
	}
	if _, err := l.Copy("shop"); err == nil {
		t.Fatal("a group isn't a copy")
	}
	if l.Group("shop").Label != "Shop" || l.Group("web") != nil || l.WorkspaceOf("web-2").Name != "shop" || l.WorkspaceOf("web") != nil {
		t.Fatal("groups")
	}
	var ss []string
	for _, s := range l.Sessions() {
		ss = append(ss, s.Name())
	}
	if !reflect.DeepEqual(ss, []string{"web", "shop", "solo"}) {
		t.Fatal(ss)
	}
	if s, _ := l.SessionFor("api"); s.Workspace == nil || s.Workspace.Name != "shop" {
		t.Fatal("a member's name gives its group")
	}
	if _, err := l.SessionFor("nope"); err == nil {
		t.Fatal("no session")
	}
	if !reflect.DeepEqual(l.Repos(), []string{"Org/web", "Org/api", "Other/solo"}) {
		t.Fatal(l.Repos())
	}
	if len(l.Names()) != 5 || !reflect.DeepEqual(names(l.CopiesOf("ORG/web")), []string{"web", "web-2"}) {
		t.Fatal("names")
	}
}

func TestSaveAndLoad(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "lists")
	l := sample("alice")
	f, err := Save(l, dir)
	if err != nil || f != filepath.Join(dir, "alice.json") {
		t.Fatal(f, err)
	}
	if st, _ := os.Stat(f); st.Mode().Perm() != 0o640 {
		t.Fatal(st.Mode())
	}
	b, _ := os.ReadFile(f)
	var d map[string]any
	json.Unmarshal(b, &d)
	if d["version"] != 1.0 || d["account"] != nil {
		t.Fatal(d)
	}
	if c := d["copies"].([]any)[2].(map[string]any); !reflect.DeepEqual(c, map[string]any{"name": "web-2", "repo": "org/WEB",
		"branch": "next", "label": "web (next)", "origin": "list", "added": 0.0}) {
		t.Fatal(c)
	}
	if !strings.Contains(string(b), "\"groups\": [\n  {\n   \"name\": \"shop\",\n   \"label\": \"Shop\",\n   \"copies\": [\n    \"api\",\n    \"web-2\"\n   ],\n   \"catalog\": \"shop\",\n   \"formerly\": []\n  }\n ]\n}\n") {
		t.Fatalf("the file's shape:\n%s", b)
	}
	back, err := Load("alice", dir)
	if err != nil || !back.Equal(l) {
		t.Fatal(back, err)
	}
	if empty, err := Load("nobody", dir); err != nil || !empty.Equal(PersonalList{Unix: "nobody"}) {
		t.Fatal("no file: an empty list")
	}
	es, _ := os.ReadDir(dir)
	var left []string
	for _, e := range es {
		left = append(left, e.Name())
	}
	if !reflect.DeepEqual(left, []string{".lock", "alice.json"}) && !reflect.DeepEqual(left, []string{"alice.json"}) {
		t.Fatal("written at once: nothing left over", left)
	}
	for _, bad := range []string{"../x", "", ".hidden"} {
		if _, err := File(bad, dir); !IsError(err) {
			t.Error("accepted", bad)
		}
	}
}

func TestTheRules(t *testing.T) {
	dir := t.TempDir()
	l := sample("a")
	broken := map[string]PersonalList{
		"a name used twice":        {"a", append(append([]config.Project{}, l.Copies...), P("web", "O/x", "x")), nil, nil},
		"a group named as a copy":  {"a", l.Copies, []config.Workspace{{Name: "web", Label: "W", Members: l.Copies[:1]}}, nil},
		"a copy in two groups":     {"a", l.Copies, append(append([]config.Workspace{}, l.Groups...), config.Workspace{Name: "g2", Label: "G", Members: l.Copies[1:2]}), nil},
		"an empty group":           {"a", l.Copies, []config.Workspace{{Name: "g", Label: "G"}}, nil},
		"a member not on the list": {"a", l.Copies[:1], []config.Workspace{{Name: "g", Label: "G", Members: []config.Project{P("x", "O/x", "x")}}}, nil},
		"a bad name":               {"a", []config.Project{P("../x", "O/x", "x")}, nil, nil},
		"a bad repository":         {"a", []config.Project{P("x", "nope", "x")}, nil, nil},
		"a bad branch":             {"a", []config.Project{{Name: "x", Repo: "O/x", Label: "x", Branch: "a..b"}}, nil, nil},
	}
	for why, bad := range broken {
		if _, err := Save(bad, dir); !IsError(err) {
			t.Error(why, err)
		}
	}
	one := PersonalList{"a", l.Copies[:1], []config.Workspace{{Name: "g", Label: "G", Members: l.Copies[:1]}}, nil}
	if _, err := Save(one, dir); err != nil {
		t.Fatal("a group of one copy is fine", err)
	}
	if _, err := one.WithoutCopy("web"); !IsError(err) {
		t.Fatal("in a group: take it out first")
	}
}

func TestParseRefusesWhatItDoesntRead(t *testing.T) {
	for _, text := range []string{"not json", "[]", `{"version": 2, "copies": []}`, `{"version": 1, "copies": "x"}`,
		`{"version": 1, "copies": [{"name": "a", "repo": "O/a"}], "groups": [{"name": "g", "copies": ["b"]}]}`} {
		if _, err := Parse(text, "a"); !IsError(err) {
			t.Error("accepted", text)
		}
	}
	l, err := Parse(`{"version": 1, "copies": [{"name": "a", "repo": "O/a"}]}`, "a")
	if p, _ := l.Copy("a"); err != nil || p.Label != "a" || p.Branch != "" || len(l.Groups) != 0 {
		t.Fatal(l, err)
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "bob.json"), []byte("garbage"), 0o644)
	if _, err := Load("bob", dir); err == nil || !strings.Contains(err.Error(), "bob.json") {
		t.Fatal(err)
	}
}

func TestFreeName(t *testing.T) {
	l := sample("a")
	if FreeName(l, "web", nil) != "web-3" || FreeName(l, "shop", nil) != "shop-2" || FreeName(l, "new", nil) != "new" ||
		FreeName(l, "new", []string{"new", "new-2"}) != "new-3" {
		t.Fatal("free names")
	}
}

func TestDictRoundTripAndFromDict(t *testing.T) {
	l := sample("alice")
	b, _ := json.Marshal(l.Dict())
	var d map[string]any
	json.Unmarshal(b, &d)
	if back := FromDict(d, ""); !back.Equal(l) {
		t.Fatalf("%+v", back)
	}
	json.Unmarshal([]byte(`{"account": "bob", "copies": [{"name": "../x", "repo": "O/x"}, {"name": "ok", "repo": "O/ok"}, "junk"],
		"groups": [{"name": "g", "copies": ["ok", "gone"]}, {"name": "", "copies": ["ok"]}]}`), &d)
	got := FromDict(d, "")
	if got.Unix != "bob" || !reflect.DeepEqual(names(got.Copies), []string{"ok"}) || len(got.Groups) != 1 ||
		!reflect.DeepEqual(names(got.Group("g").Members), []string{"ok"}) {
		t.Fatalf("%+v", got)
	}
}

func TestReposInUse(t *testing.T) {
	dir := t.TempDir()
	Save(sample("alice"), dir)
	Save(PersonalList{"bob", []config.Project{P("x", "Bob/thing", "x")}, nil, nil}, dir)
	os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{}"), 0o644)
	c, err := config.Parse(map[string]any{"domain": "example.com", "project": []map[string]any{{"name": "w", "repo": "ORG/WEB"},
		{"name": "c", "repo": "Cat/only"}}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ReposInUse(c, dir, false)
	if err != nil || !reflect.DeepEqual(got, []string{"Bob/thing", "Cat/only", "Org/api", "ORG/WEB", "Other/solo"}) {
		t.Fatal(got, err)
	}
	if _, err := ReposInUse(c, dir, true); err == nil {
		t.Fatal("strict: a file that isn't a list")
	}
}

func TestImportLegacy(t *testing.T) {
	root := t.TempDir()
	conf := filepath.Join(root, "config.toml")
	os.WriteFile(conf, []byte("domain = \"example.com\"\nadmin_account = \"tinyguy\"\n\n[[project]]\nname = \"kawmeetup-app\"\n"+
		"repo = \"Tim/kawmeetup-app\"\nlabel = \"KAW app\"\n\n[[project]]\nname = \"bot-bridge\"\nrepo = \"Tim/bot-bridge\"\n"), 0o644)
	pd, gd := filepath.Join(root, "projects.d"), filepath.Join(root, "groups.d")
	os.Mkdir(pd, 0o755)
	os.Mkdir(gd, 0o755)
	os.WriteFile(filepath.Join(pd, "kawmeetup-app-2.toml"), []byte("name = \"kawmeetup-app-2\"\nrepo = \"Tim/kawmeetup-app\"\nbranch = \"next\"\n"), 0o644)
	os.WriteFile(filepath.Join(pd, "clarity.toml"), []byte("name = \"clarity-crm\"\nrepo = \"Tim/clarity-crm\"\n"), 0o644)
	os.WriteFile(filepath.Join(gd, "kaw.toml"), []byte("name = \"kaw-meetup\"\nlabel = \"KAW\"\nprojects = [\"kawmeetup-app\", \"kawmeetup-app-2\"]\n"), 0o644)
	cd, cgd, ld := filepath.Join(root, "catalog.d"), filepath.Join(root, "catalog-groups.d"), filepath.Join(root, "lists")
	oldP, oldG, oldPeople := config.ProjectsD, config.GroupsD, People
	config.ProjectsD, config.GroupsD = pd, gd
	People = func(*config.Config) ([]string, error) { return []string{"tim", "pat", "tinyguy"}, nil }
	defer func() { config.ProjectsD, config.GroupsD, People = oldP, oldG, oldPeople }()
	homes := map[string][]string{"tim": {"kawmeetup-app", "kawmeetup-app-2", "kaw-meetup", "bot-bridge"},
		"pat": {"clarity-crm"}, "tinyguy": {"bot-bridge"}}
	var looked []string
	folders := func(unix string, ns []string) (map[string]bool, error) {
		looked = append(looked, unix)
		out := map[string]bool{}
		for _, h := range homes[unix] {
			for _, n := range ns {
				if h == n {
					out[n] = true
				}
			}
		}
		return out, nil
	}
	run := func() string {
		note, err := ImportLegacy(ImportOptions{Config: conf, ListsDir: ld, CatalogD: cd, CatalogGroupsD: cgd, Folders: folders,
			Log: func(string) {}})
		if err != nil {
			t.Fatal(err)
		}
		return note
	}
	if note := run(); !strings.Contains(note, "catalog: added 3 repositories and 1 groups") {
		t.Fatal(note)
	}
	es, _ := os.ReadDir(cd)
	var files []string
	for _, e := range es {
		files = append(files, e.Name())
	}
	sort.Strings(files)
	if !reflect.DeepEqual(files, []string{"tim__bot-bridge.toml", "tim__clarity-crm.toml", "tim__kawmeetup-app.toml"}) {
		t.Fatal(files)
	}
	c, _ := config.LoadWith(config.LoadOptions{Path: conf, CatalogD: cd, CatalogGroupsD: cgd})
	if e := c.CatalogEntryFor("tim/kawmeetup-app", false); e.Label != "KAW app" || e.ReadOnly() {
		t.Fatalf("%+v", e)
	}
	if g := c.CatalogGroupFor("kaw-meetup"); !reflect.DeepEqual(g.Repos, []string{"Tim/kawmeetup-app"}) {
		t.Fatal(g)
	}
	tim, _ := Load("tim", ld)
	if !reflect.DeepEqual(names(tim.Copies), []string{"kawmeetup-app", "bot-bridge", "kawmeetup-app-2"}) ||
		tim.Copies[2].Branch != "next" || tim.Copies[0].Origin != "migrated" {
		t.Fatalf("%+v", tim.Copies)
	}
	if g := tim.Group("kaw-meetup"); g == nil || !reflect.DeepEqual(names(g.Members), []string{"kawmeetup-app", "kawmeetup-app-2"}) || g.Catalog != "kaw-meetup" {
		t.Fatal(g)
	}
	pat, _ := Load("pat", ld)
	if !reflect.DeepEqual(names(pat.Copies), []string{"clarity-crm"}) {
		t.Fatal(pat)
	}
	looked = nil
	if note := run(); note != "nothing to import (done before)" || len(looked) != 0 {
		t.Fatal(note, looked)
	}
}

func TestWithRenamed(t *testing.T) {
	l := PersonalList{Unix: "pat"}
	for _, n := range []string{"web", "api"} {
		var err error
		if l, err = l.WithCopy(config.Project{Name: n, Repo: "O/" + n, Label: n}); err != nil {
			t.Fatal(err)
		}
	}
	web, _ := l.Copy("web")
	api, _ := l.Copy("api")
	l, err := l.WithGroup(config.Workspace{Name: "both", Label: "Both", Members: []config.Project{web, api}}, "")
	if err != nil {
		t.Fatal(err)
	}
	out, err := l.WithRenamed("web", "shop")
	if err != nil {
		t.Fatal(err)
	}
	p, err := out.Copy("shop")
	if err != nil || p.Label != "shop" || p.Repo != "O/web" || out.Names()["web"] {
		t.Fatal(p, err)
	}
	if w := out.WorkspaceOf("shop"); w == nil || w.Members[0].Name != "shop" {
		t.Fatal(w)
	}
	if _, err := l.Copy("web"); err != nil || l.Groups[0].Members[0].Name != "web" { // the list it was made from is as it was
		t.Fatal("the first list changed")
	}
	for _, to := range []string{"api", "both", "a/b"} {
		if _, err := l.WithRenamed("web", to); err == nil {
			t.Fatal(to)
		}
	}
	if _, err := l.WithRenamed("nothing", "x"); err == nil {
		t.Fatal("no such copy")
	}
}

func TestNoteIsKeptInTheFile(t *testing.T) {
	dir := t.TempDir()
	web := config.Project{Name: "web", Repo: "o/web", Label: "web"}
	l := PersonalList{Unix: "pat", Copies: []config.Project{web}}
	l, err := l.WithNote("web", " Clean main  for reviews ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Save(l, dir); err != nil {
		t.Fatal(err)
	}
	if got, err := Load("pat", dir); err != nil || got.Copies[0].Note != "Clean main for reviews" {
		t.Fatal(got, err)
	}
	for _, bad := range []any{strings.Repeat("x", 81), "two\nlines", 3} {
		if _, err := l.WithNote("web", bad); err == nil {
			t.Fatal(bad)
		}
	}
	if _, err := l.WithNote("nothing", "x"); err == nil {
		t.Fatal("no such copy")
	}
	l, _ = l.WithNote("web", "")
	Save(l, dir)
	if b, _ := os.ReadFile(filepath.Join(dir, "pat.json")); strings.Contains(string(b), "note") {
		t.Fatal("an empty note is written", string(b))
	}
}

func TestRCFullIsKeptInTheFile(t *testing.T) {
	dir := t.TempDir()
	l := PersonalList{Unix: "pat", Copies: []config.Project{{Name: "web", Repo: "o/web", Label: "web"}}}
	l, err := l.WithRCFull("web", " my  chat ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Save(l, dir); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "pat.json"))
	if !strings.Contains(string(b), `"rc_full": "my chat"`) {
		t.Fatal(string(b))
	}
	got, err := Load("pat", dir)
	if err != nil || got.Copies[0].RCFull != "my chat" {
		t.Fatal(got, err)
	}
	l, _ = l.WithRCFull("web", "")
	Save(l, dir)
	if b, _ := os.ReadFile(filepath.Join(dir, "pat.json")); strings.Contains(string(b), "rc_full") {
		t.Fatal("an empty whole name is written", string(b))
	}
}
